//! The questions that no language owns: files, directories, variables and programs.
//!
//! The content of a file is the digest of its bytes, and `… x` where it may be executed. The content of a directory is
//! `tree …`, with the digest of a list that has the name and the content of each entry. The content of a symbolic link is
//! `link …`, with where it leads: an output that is a link is kept as that link, and not as what it leads to.

use crate::accept;
use crate::apart::apart;
use crate::away::{self, Expect};
use crate::facts::{Map, Mix, Set};
use crate::foreseen::{Answered, Entry, Foreseen, Reach, START, StartPut, kind_in_list, listed_with};
use crate::hidden::{self, Hidden, Key};
use crate::message::{Answer, Own, Question};
use crate::place::{Below, Places, lexical, said};
use crate::profile::{self, Class, Span};
use crate::start::{
    ACCEPTED, arguments, environment, host, is_open_for_writing, may, nobody_stands_after, read_link, variables,
};
use crate::stays::Stays;
use crate::store::millis;
use crate::{Error, On, Result};
use memchr::memmem;
use sha2::{Digest, Sha256};
use std::cell::{Cell, OnceCell, Ref, RefCell};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet, hash_map};
use std::ffi::{CString, OsStr, OsString};
use std::fmt::Write as _;
use std::fs::{self, File, FileType, Metadata, TryLockError};
use std::hash::{BuildHasher as _, BuildHasherDefault};
use std::io::{self, ErrorKind, Read};
use std::os::fd::AsRawFd as _;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::{FileTypeExt, MetadataExt, OpenOptionsExt, PermissionsExt};
use std::path::{Component, Path, PathBuf};
use std::rc::Rc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, Once, OnceLock, PoisonError, RwLock};
use std::time::{Duration, Instant, SystemTime};

/// The answer for something that is there and may not be read.
pub const REFUSED: &str = "not readable";

/// The answer for a path that leads through something that is no directory, or for a directory where something else is. A
/// program gets another error there than for what is missing, and can do another thing.
pub const NO_DIRECTORY: &str = "no directory";

/// What stands before the target of a symbolic link in a list.
pub const LINK: &[u8] = b"link ";

/// What stands before the target of a symbolic link that is no text, which follows in hexadecimal.
const LINK_BYTES: &str = "link-bytes ";

/// The content of a symbolic link that leads to these bytes, which is also the answer to `link` at its path: `link …`, or
/// `link-bytes …` with the bytes in hexadecimal where they are no text. Two links have one content only where they lead to
/// the same bytes.
pub fn link_content(to: &[u8]) -> String {
    match std::str::from_utf8(to) {
        Ok(to) => format!("link {to}"),
        Err(_) => to.iter().fold(LINK_BYTES.to_owned(), |mut text, byte| {
            let _ = write!(text, "{byte:02x}");
            text
        }),
    }
}

/// Where the link of this content leads, or `None` where it is no link's content.
pub fn link_target(content: &str) -> Option<Vec<u8>> {
    if let Some(hex) = content.strip_prefix(LINK_BYTES) {
        let pairs = hex.as_bytes().chunks(2);
        return pairs.map(|pair| u8::from_str_radix(std::str::from_utf8(pair).ok()?, 16).ok()).collect();
    }
    content.strip_prefix("link ").map(|to| to.as_bytes().to_vec())
}

/// What stands for the content of a file of which nobody knows any more what was in it ([`any_of`]).
const ANY: &str = "?";

/// The content of an output of which only its place is known, and whether it was a file, a directory or a link. No content of
/// anything that is there is equal to it.
pub fn any_of(content: &str) -> String {
    any(kind_of(content).0)
}

/// The same for what is of this kind.
pub fn any(kind: Kind) -> String {
    match kind {
        Kind::File | Kind::Program => ANY.to_owned(),
        Kind::Tree => format!("tree {ANY}"),
        // The system makes no link that leads to nothing.
        Kind::Link => link_content(b""),
    }
}

/// Whether nobody knows what this content was ([`any_of`]).
pub fn is_any(content: &str) -> bool {
    matches!(content, ANY | "tree ?" | "link ")
}

/// How long ago a file must have changed before its times can show a later change. A file system gives the same time to
/// all that happens within one tick of the kernel, which is at most 10 ms.
const TICK: Duration = Duration::from_millis(50);

/// So long lies between two reads of a file that say together what it holds where nobody can tell who writes to it, in milliseconds.
const AGAIN_MS: u64 = 60_000;

/// The places in which the work is done, with the environment of this process.
pub struct World {
    places: Places,
    seen: RefCell<Stamps>,
    /// The files that somebody had open for writing when they were read last ([`World::known`]). They are never in
    /// [`World::seen`]: who has a file mapped can change it, and its stamp stays.
    held: RefCell<BTreeMap<PathBuf, Held>>,
    /// How often [`World::moved`] was called.
    moves: Cell<u64>,
    /// Whether no kept answer may rest on what was read of such a file, as for a unit that ended ([`World::answer_after`]).
    is_after: Cell<bool>,
    /// Of each file that nobody may write, by the path at which it was read: the first stamp that this process saw there and that
    /// still holds ([`Stamp::may_hold`]), and the most links that it saw the file with since then: the one that is left when the
    /// last other link is removed says nothing of the removal. [`World::seen`] has the last stamp, which says nothing of a moment
    /// before it.
    first: RefCell<HashMap<PathBuf, First>>,
    /// Where set, the file at this path, the answer of a unit's record, with the stamp and the most links that a look before the
    /// unit began found with that answer, and whether the run said that it got that answer ([`World::since_holding`]).
    holding: RefCell<Option<(PathBuf, Was<String>)>>,
    /// Of each file of which the store made or removed a name itself, or set its mode as it was, by device and inode: the
    /// stamp right before and the stamp right after, in their order ([`World::named`]). Only such a move of the time of a
    /// change holds a file as it was without a read ([`World::is_ours`]).
    own: RefCell<HashMap<(u64, u64), Steps>>,
    /// Whether such a move came since all that is known was brought to them ([`World::settle_names`]).
    has_moved: Cell<bool>,
    /// The path by which each directory on the way of another path was met first, by device and inode ([`World::met_as`]).
    met: RefCell<HashMap<(u64, u64), PathBuf>>,
    accepted: Vec<String>,
    /// The variables that the plug-in gets beside `PATH`, or `None` where it gets all.
    given: Option<Vec<String>>,
    /// The plug-in with its arguments.
    command: Vec<OsString>,
    /// The first answer about each fact of the machine.
    hosts: RefCell<HashMap<String, Answer>>,
    /// What was looked at since the last write that the engine knows of, or `None` while something may write.
    looks: RefCell<Option<Looks>>,
    /// All that was looked at, where somebody looks at it again ([`World::keep_all`]).
    all: RefCell<Option<All>>,
    /// The number of the next looks that are kept.
    next: Cell<u64>,
    /// Whether looks may be kept at all: only where the engine starts every unit itself, and so knows when one may write.
    shares: Cell<bool>,
    /// A number for each path that was looked at, and how many looks were at one of them once more. This only counts.
    looked: RefCell<(Set<u64>, usize)>,
    /// [`World::device`], once it was asked.
    device: OnceCell<Option<u64>>,
    /// How many questions were asked of which the answer of the same looks was there already.
    answered_again: Cell<usize>,
    /// How many paths were followed to see whose output they lead to ([`Ways`]), and how many directories on their way.
    followed: Cell<(usize, usize)>,
    /// Where set, a kept look from before this time is not used, but taken anew ([`World::anew_since`]).
    fresh: Cell<Option<SystemTime>>,
    /// The time that was given last ([`World::now`]).
    last_time: Cell<SystemTime>,
    /// How often such a look was given where a kept one is older ([`World::after_read`]).
    anew: Cell<usize>,
    /// The time of the look which says what the file held that was read last, where one does ([`World::known`]).
    read_by_look: Cell<Option<SystemTime>>,
    /// Whether a stamp was taken that was not among those remembered.
    learned: Cell<bool>,
    /// The kept looks for which it is known whether the rights in [`World::seen`] are of this user ([`World::rights_hold`]).
    rights_of: Cell<Option<u64>>,
    /// The answer to each [`Question::Load`], as the engine found it.
    loads: RefCell<BTreeMap<String, Answer>>,
    /// The questions about files that were there and not read when they were looked at, each with why ([`World::why_not_read`]).
    not_read: RefCell<HashMap<Question, String>>,
    /// The directories of which it is known whether they left their place ([`World::watch_way`]).
    stays: RefCell<Stays>,
    /// How the values of variables are hidden, once that is known.
    hidden: OnceCell<Hidden>,
    /// The variables that hold no secret, as the host says.
    plain: Vec<String>,
    /// What a status foresees at the places of outputs that a run would put back ([`World::foresee`]).
    foreseen: RefCell<Foreseen>,
    /// The directories of the host's own cache: a symbolic link into one of them, where an output has to be, is the host's
    /// copy of a content and no result of a unit ([`World::checking_out`]).
    checkouts: Vec<PathBuf>,
}

/// What was read of a file that somebody had open for writing.
struct Held {
    /// The stamp that it had.
    stamp: Stamp,
    /// [`World::moves`] when it was read.
    moves: u64,
    /// Its content, where the stamp was the same after the read and no longer a new one.
    content: Option<String>,
}

/// An answer that is kept, with how many outputs were foreseen to be put back when it was found ([`Foreseen::count`]), and with the
/// time right before that where the question [`is_of_entries`]. The last part is of the look after it was read.
type KeptAnswer = (Option<Answer>, u64, Option<SystemTime>, AfterRead);

/// How what an answer rests on is, looked at after the answer was read ([`World::after_read`]).
#[derive(Clone, Copy, Debug)]
struct AfterRead {
    /// From when on a look came after the read.
    read: SystemTime,
    /// What such looks say that the kept ones do not, once somebody asked: [`Since::Same`] where that is nothing.
    is: Option<Since>,
}

/// Looks that are used again: one for each path and fact, shared by all units, while nothing that the run does writes.
struct Looks {
    /// No other looks of this process have this number. What is worked out from them holds as long as it is the same. It is
    /// another one once an answer went ([`World::gone_since`]).
    number: u64,
    /// The number that they began with.
    first: u64,
    /// The moment before all of them: what is decided with them counts from there, so that a later change shows next time.
    at: Moment,
    /// What `lstat` gave, and what `stat` gave, each with the time right before it looked. The key is the bytes of the path:
    /// a path hashes and compares itself by its parts, which is far more work, and byte equality is the stricter of the two,
    /// so a key that is not found can only cost a look and never give a wrong answer.
    there: [Map<Vec<u8>, Look>; 2],
    /// The same for each look that was taken anew ([`World::anew_since`]). It serves only whoever needs one from its time on: one
    /// request to the plug-in asks for many units, and what their answers rest on is mostly the same.
    anew: [Map<Vec<u8>, Look>; 2],
    /// Where each link leads, by the bytes of the path.
    links: Map<Vec<u8>, Option<PathBuf>>,
    /// How each directory on the way of a path leads elsewhere ([`Ways`]), by the bytes of its path as [`Path::components`]
    /// gives it. Each was worked out from the looks at paths and links above, and goes with any of them.
    ways: Map<Vec<u8>, Option<Rc<Way>>>,
    /// The answers ([`KeptAnswer`]).
    answers: Map<Question, KeptAnswer>,
    /// The questions whose answers went while the others stayed, each with the number of the looks since then.
    gone: Vec<(u64, Question)>,
    /// Where the engine put an output while these looks stayed, each with the number of the looks since then.
    put: Vec<(u64, PathBuf)>,
    /// The looks by their paths, once an output was put.
    by_path: Option<ByPath>,
}

/// The questions that were answered and the paths that were looked at, by path. It has those in the project and those above
/// it, as every output is below the project.
struct ByPath {
    root: PathBuf,
    /// By the bytes of the path without `.` and `..`, so that all below a directory lie side by side behind `directory/`.
    paths: BTreeMap<OsString, Seen>,
}

/// What was found at one path.
#[derive(Default)]
struct Seen {
    /// The paths that were looked at, as they were written.
    paths: Vec<PathBuf>,
    questions: Vec<Question>,
}

impl ByPath {
    fn of(root: &Path, looks: &Looks) -> Self {
        let mut all = Self { root: lexical(root), paths: BTreeMap::new() };
        let paths = looks.there.iter().flat_map(Map::keys).chain(looks.links.keys());
        paths.for_each(|path| all.add_path(Path::new(OsStr::from_bytes(path))));
        looks.answers.keys().for_each(|question| all.add_question(question));
        all
    }

    fn at(&mut self, path: &Path) -> Option<&mut Seen> {
        let path = lexical(&self.root.join(path));
        let is_near = path.starts_with(&self.root) || self.root.starts_with(&path);
        is_near.then(|| self.paths.entry(path.into_os_string()).or_default())
    }

    fn add_path(&mut self, path: &Path) {
        if let Some(seen) = self.at(path)
            && !seen.paths.iter().any(|one| one == path)
        {
            seen.paths.push(path.to_owned());
        }
    }

    fn add_question(&mut self, question: &Question) {
        if let Some(seen) = path_of(question).and_then(|path| self.at(Path::new(path))) {
            seen.questions.push(question.clone());
        }
    }

    /// Takes out all that was found at these paths, above them or below them: what a write there can change.
    fn take(&mut self, paths: &[PathBuf]) -> Vec<Seen> {
        let (mut taken, mut above) = (Vec::new(), HashSet::new());
        for path in paths {
            let path = lexical(path);
            let mut below = path.clone().into_os_string();
            below.push("/");
            let is_below = |one: &OsString| one.as_bytes().starts_with(below.as_bytes());
            let below: Vec<OsString> =
                self.paths.range(below.clone()..).map(|(one, _)| one.clone()).take_while(is_below).collect();
            taken.extend(below.into_iter().filter_map(|one| self.paths.remove(&one)));
            // What is above a directory that was taken went with it.
            for one in path.ancestors().take_while(|one| !above.contains(*one)).map(Path::to_owned).collect::<Vec<_>>()
            {
                taken.extend(self.paths.remove(one.as_os_str()));
                above.insert(one);
            }
        }
        taken
    }
}

/// The path that a question asks about, where it asks about one.
pub fn path_of(question: &Question) -> Option<&str> {
    match question {
        Question::File(path)
        | Question::Link(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::May(path, _)
        | Question::Tree(path) => Some(path),
        // Each kind by its name: a new one that asks about a path and is not here would keep its look after an output was put
        // back there.
        Question::Variable(_)
        | Question::Variables(())
        | Question::Arguments(())
        | Question::Host(_)
        | Question::Accepted(_)
        | Question::Program(_)
        | Question::OnPath(_)
        | Question::Place(_)
        | Question::Output(..)
        | Question::Made(())
        | Question::Units(_)
        | Question::Asks(_)
        | Question::MayKeep(_)
        | Question::View(_)
        | Question::Own(..)
        | Question::Load(_) => None,
    }
}

/// How a path leads elsewhere than its text says. What a question about it asks is at the end, and each link on the way says
/// where that is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Way {
    /// Where each link on the way lies, without a link before it and without `..`.
    links: Vec<PathBuf>,
    /// The directories out of which a `..` leads up, each as `links`. The path leads nowhere where one of them is not there.
    ups: Vec<PathBuf>,
    /// Where the path ends, without a link and without `..`.
    end: PathBuf,
    /// The path by which this process met the same place first, where that is another one: a mount leads there too, and the
    /// text of no path says so ([`World::met_as`]).
    met: Option<PathBuf>,
}

impl Way {
    /// Where the path ends, without a link and without `..`.
    pub fn end(&self) -> &Path {
        &self.end
    }

    /// The same, and the path by which that place was met first.
    fn ends(&self) -> impl Iterator<Item = &Path> {
        [self.end.as_path()].into_iter().chain(self.met.as_deref())
    }
}

/// The path of a question, or of an output, with all that says what is there.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct At {
    /// The path from the root of the file system, as it is written.
    path: PathBuf,
    /// Whether the question asks about what is below that too.
    has_below: bool,
    /// How it leads there, or `None` where its text says it, as for most.
    way: Option<Rc<Way>>,
}

impl At {
    /// Each path at which a write changes what is asked about, and whether one below it does so too: nothing is below a
    /// link.
    pub fn places(&self) -> impl Iterator<Item = (&Path, bool)> {
        let way = self.way.as_deref();
        let ends = way.into_iter().flat_map(Way::ends).map(|end| (end, self.has_below));
        let links = way.into_iter().flat_map(|way| &way.links).map(|link| (link.as_path(), false));
        [(self.path.as_path(), self.has_below)].into_iter().chain(ends).chain(links)
    }

    /// The directories out of which the path goes up again: it needs them, though it does not end in one of them.
    pub fn ups(&self) -> impl Iterator<Item = &Path> {
        self.way.iter().flat_map(|way| &way.ups).map(PathBuf::as_path)
    }

    /// The path of an output as it is written, and where it is where that is not the same.
    pub fn as_output(&self) -> impl Iterator<Item = &Path> {
        [self.path.as_path()].into_iter().chain(self.way.as_deref().into_iter().flat_map(Way::ends))
    }

    /// Where an output is, without a link on the way, by each path that is known of that.
    pub fn without_links(&self) -> impl Iterator<Item = &Path> {
        let text = self.way.is_none().then_some(self.path.as_path());
        text.into_iter().chain(self.way.as_deref().into_iter().flat_map(Way::ends))
    }

    /// The same question with what is below its path: a directory is there once something is in it.
    pub fn with_below(self) -> Self {
        Self { has_below: true, ..self }
    }

    /// Whether this is in that output, and no link that lies in the output leads out of it again.
    pub fn is_in(&self, output: &Self) -> bool {
        let is_at_or_above = |link: &PathBuf| output.as_output().any(|output| output.starts_with(link));
        match &self.way {
            None => output.as_output().any(|output| self.path.starts_with(output)),
            Some(way) => {
                let is_there = [self.path.as_path()]
                    .into_iter()
                    .chain(way.ends())
                    .chain(way.links.iter().map(PathBuf::as_path))
                    .any(|path| {
                        let goes_up = path.components().any(|part| part == Component::ParentDir);
                        !goes_up && output.as_output().any(|output| path.starts_with(output))
                    });
                is_there && way.links.iter().all(is_at_or_above)
            }
        }
    }
}

/// Finds the ways of paths, that of each directory once: for all who use the looks that the world keeps, and where it keeps
/// none, for this one alone. So it is for one moment.
pub struct Ways<'w> {
    world: &'w World,
    dirs: Map<Vec<u8>, Option<Rc<Way>>>,
    /// How many links the path that is followed now may still go through.
    left: u32,
}

impl<'w> Ways<'w> {
    /// By the looks that this world keeps, where it does.
    pub fn new(world: &'w World) -> Self {
        Self { world, dirs: Map::default(), left: LINKS }
    }

    /// Where this question asks, if it asks about a path.
    pub fn of(&mut self, question: &Question) -> Option<At> {
        let path = as_parts(self.world.place(path_of(question)?));
        let way = self.way(&path, !matches!(question, Question::Link(_)));
        // A right is one of the path itself, however much is written below it.
        let has_below = !matches!(question, Question::File(_) | Question::Link(_) | Question::May(..));
        Some(At { path, has_below, way })
    }

    /// How the directory with this path leads elsewhere, which is as [`Path::components`] gives it. An output in it that is
    /// there by its name lies where this ends ([`Ways::of_output`]).
    pub fn of_dir(&mut self, dir: &Path) -> Option<Rc<Way>> {
        let (paths, dirs) = self.world.followed.get();
        self.world.followed.set((paths + 1, dirs));
        self.left = LINKS;
        self.dir(dir)
    }

    /// Where the output at this path is. An output that is a link is that link: two of them can lead to one file, which
    /// neither unit has as its output.
    pub fn of_output(&mut self, path: PathBuf) -> At {
        let path = as_parts(path);
        let way = self.way(&path, false);
        At { path, has_below: true, way }
    }

    fn way(&mut self, path: &Path, to_the_end: bool) -> Option<Rc<Way>> {
        let (paths, dirs) = self.world.followed.get();
        self.world.followed.set((paths + 1, dirs));
        self.left = LINKS;
        self.follow(path, to_the_end)
    }

    /// The way of a path that is as [`Path::components`] gives it. A link at its end is followed where `to_the_end` says so.
    fn follow(&mut self, path: &Path, to_the_end: bool) -> Option<Rc<Way>> {
        let above = self.dir(path.parent()?);
        let Some(Component::Normal(name)) = path.components().next_back() else {
            // `..` leads up from where the way is by then, and not from the text before it.
            let (links, mut ups, end) = above.map_or_else(
                || (Vec::new(), Vec::new(), path.parent().unwrap_or(path).to_owned()),
                |above| (above.links.clone(), above.ups.clone(), above.end.clone()),
            );
            ups.push(end.clone());
            let end = end.parent().map(Path::to_owned).unwrap_or(end);
            return Some(Rc::new(Way { links, ups, end, met: None }));
        };
        let at = above.as_ref().map(|above| above.end.join(name));
        let there = at.as_deref().unwrap_or(path);
        let found = if to_the_end && self.left > 0 { self.world.there(there, false).ok() } else { None };
        let is_link = found.as_ref().is_some_and(Metadata::is_symlink);
        let to = if is_link { self.world.read_link(there) } else { None };
        let (mut links, mut ups) =
            above.as_ref().map(|above| (above.links.clone(), above.ups.clone())).unwrap_or_default();
        let Some(to) = to else {
            // What is not there yet is below the nearest directory that is.
            let met = above.and_then(|above| Some(above.met.as_ref()?.join(name)));
            let met = match found.filter(Metadata::is_dir) {
                Some(found) => self.world.met_as(there, met, &found),
                None => met,
            };
            if at.is_none() && met.is_none() {
                return None;
            }
            return Some(Rc::new(Way { links, ups, end: there.to_owned(), met }));
        };
        self.left -= 1;
        links.push(there.to_owned());
        let to: PathBuf = there.parent().unwrap_or(there).join(to).components().collect();
        let (end, met) = match self.follow(&to, true).as_deref() {
            None => (to, None),
            Some(rest) => {
                links.extend(rest.links.iter().cloned());
                ups.extend(rest.ups.iter().cloned());
                (rest.end.clone(), rest.met.clone())
            }
        };
        Some(Rc::new(Way { links, ups, end, met }))
    }

    fn dir(&mut self, path: &Path) -> Option<Rc<Way>> {
        if let Some(way) = self.world.way_of(path).or_else(|| self.dirs.get(bytes(path)).cloned()) {
            return way;
        }
        let (paths, dirs) = self.world.followed.get();
        self.world.followed.set((paths, dirs + 1));
        let way = self.follow(path, true);
        // A path that ran out of links says nothing of its directories.
        if self.left > 0 && !self.world.keep_way(path, &way) {
            self.dirs.insert(bytes(path).to_vec(), way.clone());
        }
        way
    }
}

/// Device and inode of the directory at this path.
#[cfg(not(test))]
fn dir_number(_: &Path, found: &Metadata) -> (u64, u64) {
    (found.dev(), found.ino())
}

/// The same, but for a directory of which a test says that it is another one, as a mount would make it: most systems let no test
/// mount anything.
#[cfg(test)]
fn dir_number(path: &Path, found: &Metadata) -> (u64, u64) {
    let other = tests::MOUNTED.with_borrow(|mounted| mounted.get(path).cloned());
    let found = other.and_then(|other| fs::symlink_metadata(other).ok()).unwrap_or_else(|| found.clone());
    (found.dev(), found.ino())
}

/// The stamps right before and right after each step of the store's own on one file, in their order ([`World::named`]).
type Steps = Vec<(Stamp, Stamp)>;

/// What a look at a path found, with the time right before it, and the time right before the last look that found the same.
type Look = (std::result::Result<Metadata, ErrorKind>, SystemTime, SystemTime);

/// All that was looked at since [`World::keep_all`], but what [`Looks`] has now.
#[derive(Default)]
struct All {
    /// What the last look at each path found, as in [`Looks::there`].
    there: [Map<Vec<u8>, Look>; 2],
    /// The last answer to each question that [`is_of_entries`], with the time right before it.
    answers: Map<Question, (Option<Answer>, SystemTime)>,
    /// The directories whose times said that no entry came or went.
    listed: HashSet<PathBuf>,
    /// Where a look or an answer was another one than the one before, with the time right before the last that was as that one.
    other: Vec<(PathBuf, SystemTime)>,
    /// The same for a directory of which only the entries were others. That counts where it is `listed`.
    entries: Vec<(PathBuf, SystemTime)>,
}

impl All {
    fn take(&mut self, looks: Looks, places: &Places) {
        for (follow, theirs) in [false, true].into_iter().zip(looks.there) {
            if self.there[usize::from(follow)].is_empty() {
                self.there[usize::from(follow)] = theirs;
            } else {
                theirs.into_iter().for_each(|(path, look)| self.look(path, follow, look));
            }
        }
        for (question, (answer, _, at, _)) in looks.answers {
            if let Some(at) = at {
                self.answer(question, answer, at, places);
            }
        }
    }

    fn look(&mut self, path: Vec<u8>, follow: bool, look: Look) {
        match self.there[usize::from(follow)].entry(path) {
            hash_map::Entry::Occupied(mut last) if is_same(&last.get().0, &look.0, true) => last.get_mut().2 = look.2,
            hash_map::Entry::Occupied(mut last) => {
                // A directory with another entry is another one only where its times are to say that none came or went.
                let others = if is_same(&last.get().0, &look.0, false) { &mut self.entries } else { &mut self.other };
                let path = Path::new(OsStr::from_bytes(last.key())).to_owned();
                others.push((path, last.insert(look).2));
            }
            hash_map::Entry::Vacant(none) => drop(none.insert(look)),
        }
    }

    /// The paths below this one that were looked at.
    fn below(&self, path: &Path) -> Vec<PathBuf> {
        let all = self.there.iter().flat_map(Map::keys).map(|one| Path::new(OsStr::from_bytes(one)));
        all.filter(|one| one.starts_with(path) && *one != path).map(Path::to_owned).collect()
    }

    /// Takes what is at this path now for what each look at it found.
    fn is_there_now(&mut self, path: &Path) {
        for follow in [false, true] {
            if let Some(look) = self.there[usize::from(follow)].get_mut(bytes(path)) {
                *look = look_at(path, follow);
            }
        }
    }

    /// Takes this for what the engine brought to this path, at which nothing was right before that. Where a look had found
    /// something there, somebody took it away since then.
    fn is_filled(&mut self, path: PathBuf, there: &Metadata) {
        let now = SystemTime::now();
        let mut went = None;
        for (follow, looks) in self.there.iter_mut().enumerate() {
            if follow == 0 || looks.contains_key(bytes(&path)) {
                let was = looks.insert(bytes(&path).to_vec(), (Ok(there.clone()), now, now));
                went = went.or(was.filter(|was| was.0.is_ok()).map(|was| was.2));
            }
        }
        self.other.extend(went.map(|then| (path, then)));
    }

    /// Takes what is at this path as left there by the engine, with all below it.
    fn is_left(&mut self, path: &Path, is_first: bool) {
        let look = look_at(path, false);
        let is_dir = look.0.as_ref().is_ok_and(Metadata::is_dir);
        let was = self.there[0].insert(bytes(path).to_vec(), look);
        if is_first && (is_dir || was.is_some_and(|was| was.0.is_ok_and(|was| was.is_dir()))) {
            for below in self.below(path) {
                for there in &mut self.there {
                    there.remove(bytes(&below));
                }
            }
        }
        if is_dir {
            self.listed.insert(path.to_owned());
            names(path).into_iter().flatten().for_each(|entry| self.is_left(&entry.path(), false));
        }
    }

    fn answer(&mut self, question: Question, answer: Option<Answer>, at: SystemTime, places: &Places) {
        let Some(path) = path_of(&question).map(|path| places.root().join(path)) else { return };
        if let Some((was, then)) = self.answers.insert(question, (answer.clone(), at))
            && was != answer
        {
            self.other.push((path, then));
        }
    }
}

/// What a write of the engine can change of all that was looked at: what is at these paths, and the answers to these questions
/// ([`World::begins_to_write`]).
#[derive(Default)]
pub struct Write {
    /// Where it writes.
    places: Vec<PathBuf>,
    /// The directories that a new entry there changes: each above, up to the first that is there already.
    dirs: BTreeSet<PathBuf>,
    questions: Vec<Question>,
}

/// Whether the change that this look found at `at`, a path without a link on the way, was one of the content: an entry that came into the
/// directory or went, or a write to the file. That gives one time as both, and another name, mode, owner or access list gives only the
/// time of the change. But the kernel writes the two times one after the other, and a look between them finds them apart. So where they
/// are, a second look decides: an entry or a write has given the content that time by now, or a later one. Who brings an entry holds the
/// directory's lock for both times, however long it gets no processor between them, and a listing waits for that lock.
///
/// Another name or mode with an entry after it counts as an entry, as it does where the first look comes after both. So who has to know of
/// another name asks the directory above too.
fn is_of_content(at: &Path, there: &Metadata) -> bool {
    let was = Stamp::of(there);
    if was.changed == was.modified {
        return true;
    }
    // At a file it fails, and nothing waits.
    let _ = fs::read_dir(at).map(|mut entries| entries.next());
    let moved = |now: Stamp| now.file == was.file && now.modified != was.modified && now.modified >= was.changed;
    fs::symlink_metadata(at).is_ok_and(|now| moved(Stamp::of(&now)))
}

/// What is at a path now.
fn look_at(path: &Path, follow: bool) -> Look {
    let at = SystemTime::now();
    let found = if follow { fs::metadata(path) } else { fs::symlink_metadata(path) };
    (found.map_err(|error| error.kind()), at, at)
}

/// Whether an error of a look says what is there: nothing, or something that this user may not look at. With each other one the
/// engine could not look. That is no answer, and never a reason to keep something.
pub(crate) fn is_answer(error: &io::Error) -> bool {
    says_what_is_there(error.kind())
}

fn says_what_is_there(error: ErrorKind) -> bool {
    matches!(error, ErrorKind::NotFound | ErrorKind::NotADirectory | ErrorKind::PermissionDenied)
}

/// Whether a directory is at this path, or where a link there leads, or nobody could tell.
fn can_be_dir(path: &Path) -> bool {
    fs::metadata(path).map_or_else(|error| !is_answer(&error), |there| there.is_dir())
}

/// Whether what is at this path is on a file system that the kernel makes up, or nobody could tell.
fn can_be_made_up(path: &Path) -> bool {
    path.canonicalize().map_or(true, |real| is_made_up(&real))
}

/// Whether two looks found the same. Of a directory on the way only itself counts, and not that another entry is in it: a
/// temporary directory gets one all the time. Where its entries count, `is_listed` says so.
fn is_same(
    then: &std::result::Result<Metadata, ErrorKind>,
    now: &std::result::Result<Metadata, ErrorKind>,
    is_listed: bool,
) -> bool {
    match (then, now) {
        (Ok(then), Ok(now)) => {
            let (was, is) = (Stamp::of(then), Stamp::of(now));
            if then.is_dir() && now.is_dir() && !is_listed {
                (was.file, was.mode) == (is.file, is.mode)
            } else {
                was == is || !then.is_dir() && was.may_hold(&is, now.nlink())
            }
        }
        (Err(then), Err(now)) => then == now && says_what_is_there(*now),
        _ => false,
    }
}

/// Whether the answer to this question rests on which entries a directory has, or on more below it.
fn is_of_entries(question: &Question) -> bool {
    matches!(question, Question::Dir(_) | Question::DirWithout(..) | Question::OthersIn(..) | Question::Tree(_))
}

/// While these stay the same, a file counts as unchanged.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Stamp {
    /// Its device and its inode.
    pub file: (u64, u64),
    /// Its size.
    pub size: u64,
    /// Its type and who may use it.
    pub mode: u32,
    /// The seconds and nanoseconds at which anything of it changed last.
    pub changed: (i64, i64),
    /// The seconds and nanoseconds at which its content changed last.
    pub modified: (i64, i64),
}

/// What a look before a unit ran found of the file of one of its answers, and what the run said of it
/// ([`World::since_holding`]).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Was<C> {
    /// The stamp of the file then.
    pub stamp: Stamp,
    /// The most names that it was seen with since it had that answer.
    pub links: u64,
    /// That answer, the digest of the file.
    pub content: C,
    /// Whether the run said by digest that it got that answer, and no other one.
    pub said: bool,
}

/// What was found out about files, which holds as long as each has the same stamp.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Stamps {
    /// By path.
    pub files: HashMap<PathBuf, Known>,
    /// For whom and under which mounts each [`Known::may`] holds ([`whose_rights`]), or nothing where none is known.
    pub whose: String,
    /// By path, what was read of a file for which one read is not enough.
    pub once: HashMap<PathBuf, ReadOnce>,
}

/// What one read gave of a file on a file system that can't tell who writes to it. It holds for the stamp once a later read gives the
/// same, and until then nothing rests on it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ReadOnce {
    /// The stamp that the file had.
    pub stamp: Stamp,
    /// Its content.
    pub content: String,
    /// When that read was over, in milliseconds since 1970.
    pub at: u64,
}

impl Stamps {
    /// Takes what somebody else found later.
    pub fn take(&mut self, later: Self) {
        if !self.once.is_empty() {
            let is_open = |path: &PathBuf, once: &mut ReadOnce| {
                later.files.get(path).is_none_or(|known| known.stamp != once.stamp || known.content.is_none())
            };
            self.once.retain(is_open);
        }
        // A store knows many files, and to put each into another map takes longer than to read them.
        if self.files.is_empty() {
            self.files = later.files;
        } else {
            self.files.extend(later.files);
        }
        if !later.whose.is_empty() {
            self.whose = later.whose;
        }
        for (path, once) in later.once {
            self.take_once(path, once);
        }
    }

    /// Takes what one read gave, unless more is known of the file with this stamp. Gives whether it did.
    fn take_once(&mut self, path: PathBuf, once: ReadOnce) -> bool {
        let is_known = |known: &Known| known.stamp == once.stamp && known.content.is_some();
        // A clock that was put back can give a time that is still to come, and that one says nothing.
        let is_earlier = |had: &ReadOnce| had.stamp == once.stamp && had.content == once.content && had.at <= once.at;
        if self.files.get(&path).is_some_and(is_known) || self.once.get(&path).is_some_and(is_earlier) {
            return false;
        }
        self.once.insert(path, once);
        true
    }
}

/// What was found out about what is at a path.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Known {
    /// The stamp that it had.
    pub stamp: Stamp,
    /// The content of a file, where it was read.
    pub content: Option<String>,
    /// What the user may do with it: a bit for each right to which the kernel said "yes" ([`right_bit`]).
    pub may: u8,
    /// The most links that the file was seen with since it had this content, or 0 where nobody counted them. The one link
    /// that is left once the others are removed says nothing of their removal, which moved the time of a change
    /// ([`World::named`]): a cache whose objects are also in other places removes one of them.
    pub links: u64,
}

impl Known {
    /// What was read of a file.
    pub fn content(stamp: Stamp, content: String) -> Self {
        Self { stamp, content: Some(content), may: 0, links: 0 }
    }
}

/// What this process saw of a file that nobody may write, the first time that it saw it ([`World::held_since`]).
#[derive(Clone, Debug)]
struct First {
    /// Its stamp then.
    stamp: Stamp,
    /// The most links that it was seen with since.
    links: u64,
    /// The digest of its bytes with that stamp, where they were read.
    content: Option<String>,
    /// A later stamp of it with which it was read again and had those bytes still.
    checked: Option<Stamp>,
}

/// The bit of [`Known::may`] for a right that a question can be about ([`Question::May`]).
fn right_bit(what: &str) -> Option<u8> {
    ["read", "write", "run"].iter().position(|one| *one == what).map(|number| 1 << number)
}

impl Stamp {
    /// Whether it is of a file. The numbers are POSIX's; in `libc` their type is another one on each system.
    pub(crate) const fn is_file(&self) -> bool {
        self.mode & 0o170_000 == 0o100_000
    }

    /// Whether it is of a directory.
    pub(crate) const fn is_dir(&self) -> bool {
        self.mode & 0o170_000 == 0o040_000
    }

    pub(crate) fn of(there: &Metadata) -> Self {
        Self {
            file: (there.dev(), there.ino()),
            size: there.size(),
            mode: there.mode(),
            changed: (there.ctime(), there.ctime_nsec()),
            modified: (there.mtime(), there.mtime_nsec()),
        }
    }

    /// The stamp that a plug-in gives ([`crate::message::Stamped`]).
    pub(crate) fn given(stamped: &crate::message::Stamped) -> Self {
        Self {
            file: (stamped.device, stamped.inode),
            size: stamped.size,
            mode: stamped.mode,
            changed: stamped.changed,
            modified: stamped.modified,
        }
    }

    /// Whether anything of it can have changed at or after this time. The other time says nothing, because anybody can set it.
    fn since(&self, time: SystemTime) -> bool {
        crate::clock::is_since(self.changed, time)
    }

    /// Reads something of what has this stamp, and says whether that may be kept for it ([`crate::clock::read_for`]).
    fn read_for<T>(&self, path: &Path, read: impl FnOnce() -> T) -> (T, bool) {
        crate::clock::read_for(path, self.changed, read)
    }

    /// Whether a file whose stamp is now `now`, with `links` links, may have the content that it had with this stamp: the
    /// stamp is the same, or only the time of a change moved, of a file that nobody may write and that has more than one link.
    /// A link that is made to it elsewhere moves that time: a cache that links its objects into several places. But who gives
    /// the file the right to write, edits it, sets its times back and takes the right away again moves no more. So this serves
    /// only two looks within one run, where a miss makes it late by one run at most, or reads it again; what a later run keeps
    /// and what the store hands out hold only with the same stamp, or a move that the store made itself ([`World::is_ours`]).
    pub(crate) fn may_hold(&self, now: &Self, links: u64) -> bool {
        self == now || (links > 1 && now.mode & 0o222 == 0 && Self { changed: now.changed, ..*self } == *now)
    }
}

/// Whether each file that this look found has a content that was read under its stamp.
fn all_known(seen: &HashMap<PathBuf, Known>, at: &Path, look: &away::Look) -> bool {
    let is_file = look.stamp.is_file();
    let is_known = |known: &Known| known.content.is_some() && known.stamp == look.stamp;
    (!is_file || seen.get(at).is_some_and(is_known))
        && look.below.iter().all(|(name, look)| all_known(seen, &at.join(name), look))
}

/// A moment from which on something is watched.
#[derive(Clone, Copy, Debug)]
pub struct Moment {
    /// What changed before it has an earlier time in its file system.
    time: SystemTime,
    system: SystemTime,
    clock: Instant,
}

impl Moment {
    /// The moment that is now, for which the file system gives this time.
    pub fn now(time: SystemTime) -> Self {
        // The project can be on another file system than the one that gave this time, and that one's clock can be ahead.
        let system = SystemTime::now();
        Self { time: time.min(system), system, clock: Instant::now() }
    }

    /// The earlier of two.
    pub fn min(self, other: Self) -> Self {
        if self.clock <= other.clock { self } else { other }
    }

    /// The moment at `then`, which the system clock gave as `system_then`, where that is earlier: what changed at or after
    /// `then` is a change since it. The steady clock does not count a time in which the machine slept, and the system clock
    /// can be put forward, so the time for the files is the earlier of the two ways back. A file time can be up to a tick
    /// behind the clock, so it goes back one tick more.
    pub fn back_to(self, then: Instant, system_then: SystemTime) -> Self {
        match self.clock.checked_duration_since(then) {
            Some(back) if !back.is_zero() => {
                let time = (self.time - back).min(system_then) - TICK;
                Self { time, system: self.system - back, clock: then }
            }
            _ => self,
        }
    }

    /// The moment that the system clock gives as this many nanoseconds, where that is past, before or after this one. A
    /// file whose last change was at least [`crate::clock::TICK`] before it has not changed since.
    pub fn as_of(self, nanos: u64) -> Option<Self> {
        let system = SystemTime::UNIX_EPOCH + Duration::from_nanos(nanos);
        let tick = crate::clock::TICK;
        // The clock of the files can be behind.
        let behind = self.system.duration_since(self.time).ok().filter(|behind| *behind > tick);
        (system <= SystemTime::now()).then(|| Self { time: system - tick - behind.unwrap_or_default(), ..self })
    }

    /// Whether it is later than this time, for the files.
    pub(crate) fn is_after(&self, time: SystemTime) -> bool {
        self.time > time
    }

    /// Whether it is earlier than this time, for the files.
    pub(crate) fn is_before(&self, time: SystemTime) -> bool {
        self.time < time
    }

    /// Whether what had these times changed at it or later.
    pub(crate) fn is_changed(&self, stamp: &Stamp) -> bool {
        stamp.since(self.time)
    }

    /// Whether the clock of the file times was put back since then, so that a later change can have an earlier time.
    fn is_lost(&self) -> bool {
        // In this order a pause between the two looks like no clock that was put back.
        let since = self.clock.elapsed();
        SystemTime::now() + TICK < self.system + since
    }
}

/// How many links a path can lead through.
const LINKS: u32 = 40;

/// How something is since a [`Moment`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Since {
    /// It is the same, and was all the time.
    Same,
    /// Nobody can tell.
    CannotTell,
    /// It changed.
    Changed,
}

/// Follows a path, and sees by the times of each part whether it led to another place since a moment.
struct Walk<'a> {
    world: &'a World,
    moment: Moment,
    /// Whether the answer to the question was looked up at that moment and is the same now. What came and went in between is
    /// not seen by that.
    is_known: bool,
    links: u32,
    is: Since,
    /// Whether the directories on the way are only given to [`Stays::put`].
    puts: bool,
}

impl Walk<'_> {
    fn see(&mut self, is: Since) {
        self.is = self.is.max(is);
    }

    /// Whether what is there changed since the moment.
    fn changed(&self, there: &Metadata) -> bool {
        Stamp::of(there).since(self.moment.time)
    }

    /// The same, where it can be a file that is known by this path. A link that was made to it elsewhere, or removed, is no change
    /// where the process saw this file at this path before the moment ([`World::held_since`]), nor where only its time of a
    /// change moved since the look that a unit's record rests on and it has the bytes of then ([`World::holds_but_for_its_time`]).
    fn is_another(&self, there: &Metadata, path: impl FnOnce() -> PathBuf) -> bool {
        let is_held = |path: PathBuf| {
            let time = self.moment.time;
            self.world.held_since(&path, there, time) || self.world.holds_but_for_its_time(&path, there, time)
        };
        self.changed(there) && !(there.is_file() && is_held(path()))
    }

    /// Where the path ends, if something is there. A link at the end is followed where `to_the_end` says so.
    fn follow(&mut self, mut at: PathBuf, path: &Path, to_the_end: bool) -> Option<PathBuf> {
        let mut parts = path.components().peekable();
        while let Some(part) = parts.next() {
            let name = match part {
                Component::Normal(name) => name,
                Component::RootDir => {
                    at = PathBuf::from("/");
                    continue;
                }
                Component::ParentDir => {
                    at.pop();
                    continue;
                }
                Component::CurDir | Component::Prefix(_) => continue,
            };
            let is_made_up = is_made_up(&at);
            let entries = is_made_up || self.world.there(&at, false).is_ok_and(|there| self.changed(&there));
            at.push(name);
            let there = match self.world.there(&at, false) {
                Ok(there) => there,
                Err(error) => {
                    let is_absent = matches!(error.kind(), ErrorKind::NotFound | ErrorKind::NotADirectory);
                    if !is_absent || entries && !(is_made_up && self.is_known) {
                        self.see(Since::CannotTell);
                    }
                    return None;
                }
            };
            if there.is_symlink() {
                if self.changed(&there) && !is_made_up {
                    self.see(Since::Changed);
                }
                if parts.peek().is_none() && !to_the_end {
                    return Some(at);
                }
                let to = self.world.read_link(&at).filter(|_| self.links > 0);
                let Some(to) = to else {
                    self.see(Since::CannotTell);
                    return None;
                };
                self.links -= 1;
                at.pop();
                at = self.follow(at, &to, true)?;
            } else if self.puts {
                if there.is_dir() && !is_made_up {
                    self.world.stays.borrow_mut().put(&at);
                }
            } else if there.is_dir()
                && !is_made_up
                && self.changed(&there)
                && !self.world.stays.borrow_mut().stayed(&at, &there, &self.moment)
            {
                // A new entry gives a directory two equal times. A new name for the directory gives it only one, until an
                // entry after it gives it two equal ones again. So where its parent changed too, it may have been another
                // directory for a while, whatever the answer is now. A new name changes the parent too, so where that did not
                // change, only what an overlay does at a first write below it from below can be why ([`is_copied_up_in`]).
                if !is_of_content(&at, &there) {
                    if entries || !is_copied_up_in(&at, &there, self.moment.time) {
                        self.see(Since::Changed);
                    }
                } else if entries {
                    self.see(Since::CannotTell);
                }
            }
        }
        Some(at)
    }

    /// [`Walk::all`] for a tree in which a unit changed something itself. `is_above` says in which directories it made or removed an
    /// entry, which gives a directory two equal times. What changed at `end` or later was not the unit.
    fn all_but(&mut self, at: &Path, whose: &dyn Fn(&Path) -> Whose, is_above: &dyn Fn(&Path) -> bool, end: Moment) {
        if matches!(whose(at), Whose::Own) {
            return;
        }
        let Ok(there) = self.world.there(at, false) else { return self.see(Since::CannotTell) };
        let is_by_own = || {
            let is_of_an_entry = (there.ctime(), there.ctime_nsec()) == (there.mtime(), there.mtime_nsec());
            let is_by_unit = matches!(whose(at), Whose::Made) || is_above(at) && is_of_an_entry;
            // A new name changes the directory above too ([`is_copied_up_in`]). The new entry is looked at itself: where nothing
            // of it is the unit's, it changed with this directory above it, and only a file that holds what it held is no change.
            let is_copied_up = || {
                let is_in_place =
                    at.parent().and_then(|up| self.world.there(up, false).ok()).is_some_and(|up| !self.changed(&up));
                is_in_place && is_copied_up_in(at, &there, self.moment.time)
            };
            there.is_dir() && (is_by_unit || is_copied_up()) && !end.is_changed(&Stamp::of(&there))
        };
        if self.is_another(&there, || at.to_owned()) && !is_by_own() {
            return self.see(Since::Changed);
        }
        if there.is_dir() {
            match names(at) {
                Ok(entries) => entries.iter().for_each(|entry| self.all_but(&entry.path(), whose, is_above, end)),
                Err(_) => self.see(Since::CannotTell),
            }
        }
    }

    /// Looks at the content of what is at a place: a file, or a directory with all below it. `known_as` gives the path by which
    /// each of them was read.
    fn all(&mut self, at: &Path, known_as: &dyn Fn(&Path) -> PathBuf) {
        let there = self.world.there(at, false);
        let Ok(there) = there else { return self.see(Since::CannotTell) };
        if self.is_another(&there, || known_as(at)) {
            return self.see(Since::Changed);
        }
        if there.is_dir() {
            self.world.lists(at);
            match names(at) {
                Ok(entries) => entries.iter().for_each(|entry| self.all(&entry.path(), known_as)),
                Err(_) => self.see(Since::CannotTell),
            }
        }
    }
}

impl World {
    /// Paths that are not absolute are below `root`.
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self {
            places: Places::new(root.into()),
            seen: RefCell::default(),
            held: RefCell::default(),
            moves: Cell::new(0),
            is_after: Cell::new(false),
            first: RefCell::default(),
            holding: RefCell::new(None),
            own: RefCell::default(),
            has_moved: Cell::default(),
            met: RefCell::default(),
            accepted: Vec::new(),
            given: None,
            command: Vec::new(),
            hosts: RefCell::default(),
            looks: RefCell::default(),
            all: RefCell::default(),
            next: Cell::new(0),
            shares: Cell::new(false),
            looked: RefCell::default(),
            device: OnceCell::new(),
            answered_again: Cell::new(0),
            followed: Cell::default(),
            fresh: Cell::new(None),
            last_time: Cell::new(SystemTime::UNIX_EPOCH),
            anew: Cell::new(0),
            read_by_look: Cell::new(None),
            learned: Cell::new(false),
            rights_of: Cell::new(None),
            loads: RefCell::default(),
            not_read: RefCell::default(),
            stays: RefCell::default(),
            hidden: OnceCell::new(),
            plain: Vec::new(),
            foreseen: RefCell::default(),
            checkouts: Vec::new(),
        }
    }

    /// Sets the answer to the load with this name ([`Question::Load`]): it is the same for the whole run, until it is set
    /// anew.
    pub fn set_load(&self, name: &str, answer: Answer) {
        self.loads.borrow_mut().insert(name.to_owned(), answer);
        if let Some(looks) = &mut *self.looks.borrow_mut() {
            let question = Question::Load(name.to_owned());
            looks.answers.remove(&question);
            looks.number = self.next();
            looks.gone.push((looks.number, question));
        }
    }

    fn next(&self) -> u64 {
        self.next.replace(self.next.get() + 1)
    }

    /// Lets [`World::begin_looks`] keep looks: the engine starts every unit itself, so it knows when one may write.
    pub fn share_looks(&self) {
        self.shares.set(true);
        // A run begins, or a status. Each reads such a file itself, once.
        self.held.borrow_mut().clear();
    }

    /// Whether [`World::share_looks`] was called and not ended.
    pub fn shares_looks(&self) -> bool {
        self.shares.get()
    }

    /// Ends [`World::share_looks`] and drops the looks that are kept: whoever goes on with this world can change files.
    pub fn stop_sharing_looks(&self) {
        self.shares.set(false);
        self.moved();
    }

    /// Keeps each look from the moment `at` on, if [`World::share_looks`] allows it, and gives `at`. All that is decided with
    /// them counts from `at`, which is before each of them. A look serves every later decision of the run until
    /// [`World::moved`]: an edit that someone else makes in the meantime counts in the next run.
    pub fn begin_looks(&self, at: Moment) -> Moment {
        if self.shares.get() {
            self.moved();
            let (number, none) = (self.next(), || [Map::default(), Map::default()]);
            let (there, anew) = (none(), none());
            let (links, ways, answers) = (Map::default(), Map::default(), Map::default());
            let (gone, put, by_path) = (Vec::new(), Vec::new(), None);
            let looks = Looks { number, first: number, at, there, anew, links, ways, answers, gone, put, by_path };
            *self.looks.borrow_mut() = Some(looks);
        }
        at
    }

    /// The moment from which on the looks are kept, where they are.
    pub fn looks_moment(&self) -> Option<Moment> {
        self.looks.borrow().as_ref().map(|looks| looks.at)
    }

    /// The number of the looks that are kept. While it is the same, so is each answer of [`World::answer`], and whether what
    /// it is about changed since a moment. `None` while no looks are kept: then each answer is one of its own moment.
    pub fn looks_number(&self) -> Option<u64> {
        self.looks.borrow().as_ref().map(|looks| looks.number)
    }

    /// How many looks were at a path that had been looked at before in this process.
    pub fn looked_again(&self) -> usize {
        self.looked.borrow().1
    }

    /// How many paths were looked at, each counted once.
    pub fn paths_looked_at(&self) -> usize {
        self.looked.borrow().0.len()
    }

    /// How many questions were asked of which the answer of the same looks was there already.
    pub fn answered_again(&self) -> usize {
        self.answered_again.get()
    }

    /// How many paths were followed by [`Ways`], each time that it was done.
    pub fn followed(&self) -> usize {
        self.followed.get().0
    }

    /// How many directories on the way of a path were followed by [`Ways`], each time that it was done.
    pub fn dirs_followed(&self) -> usize {
        self.followed.get().1
    }

    /// Forgets all looks, and keeps none until [`World::begin_looks`]: the run itself wrote or may write from now on, as a
    /// unit that starts or that ended.
    pub fn moved(&self) {
        self.moves.set(self.moves.get() + 1);
        let looks = self.looks.borrow_mut().take();
        if let (Some(all), Some(looks)) = (&mut *self.all.borrow_mut(), looks) {
            all.take(looks, &self.places);
        }
    }

    /// From now on what the last look at each path found is kept, also where no decision makes use of it any more, until
    /// [`World::found_another`] finds that one of them would be another one.
    pub fn keep_all(&self) {
        self.all.borrow_mut().get_or_insert_default();
    }

    /// Looks again at all that was looked at since [`World::keep_all`], and gives a path where something else is now, or was
    /// in between. It says nothing of a path of which `is_known` that it became another one after that time, which is the one
    /// right before the last look that found it as it was. The looks that are kept serve on.
    pub fn found_another(&self, is_known: impl Fn(&Path, SystemTime) -> bool) -> Option<PathBuf> {
        let mut all = self.all.borrow_mut().take()?;
        // What is asked now is looked up anew, and no part of what is looked at again.
        let kept = self.looks.borrow_mut().take();
        let looks = |follow: bool| {
            let kept = kept.iter().flat_map(move |looks| &looks.there[usize::from(follow)]);
            all.there[usize::from(follow)].iter().chain(kept).map(move |(path, look)| (path, follow, look))
        };
        let looks: Vec<_> = looks(false).chain(looks(true)).collect();
        let listed = &all.listed;
        let others = |part: &[(&Vec<u8>, bool, &Look)]| -> Vec<(PathBuf, SystemTime)> {
            let is_other = |path: &Path, follow: bool, then: &Look| {
                let is_listed = listed.contains(path);
                let now = if follow { fs::metadata(path) } else { fs::symlink_metadata(path) };
                // Nobody writes a file that the kernel makes up, and its times say nothing.
                !is_made_up(path) && !is_same(&then.0, &now.map_err(|error| error.kind()), is_listed)
            };
            let paths = part.iter().map(|(path, follow, look)| (Path::new(OsStr::from_bytes(path)), *follow, *look));
            let others = paths.filter(|(path, follow, look)| is_other(path, *follow, look));
            others.map(|(path, _, look)| (path.to_owned(), look.2)).collect()
        };
        let others = &others;
        let threads = std::thread::available_parallelism().map_or(1, usize::from).min(8);
        let others: Vec<(PathBuf, SystemTime)> = std::thread::scope(|scope| {
            let parts = looks.chunks(looks.len().div_ceil(threads).max(1024));
            let begin = |part| (part, std::thread::Builder::new().spawn_scoped(scope, move || others(part)));
            let parts: Vec<_> = parts.map(begin).collect();
            let unknown = |_| vec![("a path".into(), SystemTime::now())];
            // Where the system gives no more threads, this one looks itself.
            let found = |(part, thread): (_, std::io::Result<std::thread::ScopedJoinHandle<_>>)| {
                thread.map_or_else(|_| others(part), |one| one.join().unwrap_or_else(unknown))
            };
            parts.into_iter().flat_map(found).collect()
        });
        let entries = std::mem::take(&mut all.entries).into_iter().filter(|(path, _)| listed.contains(path));
        let mut others = others.into_iter().chain(entries).chain(std::mem::take(&mut all.other));
        let another = others.find(|(path, then)| !is_known(path, *then)).map(|(path, _)| path);
        // What a directory holds is no part of a look at it. An answer from before an output in it was foreseen to be put back
        // is another one now, although nothing changed: that costs time, and nothing is overlooked.
        let another = another.or_else(|| {
            let kept = kept.iter().flat_map(|looks| &looks.answers);
            let kept = kept.filter_map(|(question, (answer, _, at, _))| Some((question, answer, (*at)?)));
            let answers = all.answers.iter().map(|(question, (answer, at))| (question, answer, *at)).chain(kept);
            let paths =
                answers.filter_map(|(question, then, at)| Some((question, then, at, self.place(path_of(question)?))));
            let paths = paths.filter(|(_, _, at, path)| !is_known(path, *at));
            let mut others = paths.filter(|(question, then, ..)| self.answer(question) != **then);
            others.next().map(|(.., path)| path)
        });
        if another.is_none() {
            *self.all.borrow_mut() = Some(all);
        }
        *self.looks.borrow_mut() = kept;
        another
    }

    /// Has to come right before the engine writes at these places, and [`World::wrote`] right after: then [`World::found_another`]
    /// knows what the engine itself left there, and only what is another one than that is somebody else's write. What others
    /// wrote there before is noted now, as nothing shows it later.
    ///
    /// Each answer about the entries of a directory in which the engine writes is found anew before and after each write. That
    /// is nothing where nobody asked for the entries of a directory with outputs.
    pub fn begins_to_write(&self, places: Vec<PathBuf>) -> Write {
        self.begins(places, false)
    }

    /// As [`World::begins_to_write`], for places at which nothing is, and where the write itself fails if something is there by
    /// then. So what was there before is not looked at: [`World::filled`] is told what came there.
    pub fn begins_to_fill(&self, places: Vec<PathBuf>) -> Write {
        self.begins(places, true)
    }

    fn begins(&self, places: Vec<PathBuf>, are_free: bool) -> Write {
        let Some(mut all) = self.all.borrow_mut().take() else { return Write::default() };
        let mut dirs: BTreeSet<PathBuf> = BTreeSet::new();
        for place in &places {
            // Of one that is known already, those above that count are too.
            for dir in place.ancestors().skip(1) {
                if !dirs.insert(dir.to_owned()) || fs::symlink_metadata(dir).is_ok() {
                    break;
                }
            }
        }
        let written = || places.iter().filter(|_| !are_free);
        let below: Vec<PathBuf> =
            written().filter(|place| can_be_dir(place)).flat_map(|place| all.below(place)).collect();
        for path in written().chain(&dirs).chain(&below) {
            for follow in [false, true] {
                if all.there[usize::from(follow)].contains_key(bytes(path)) {
                    all.look(bytes(path).to_vec(), follow, look_at(path, follow));
                }
            }
        }
        // A path sorts by its parts, so what is below a path comes right after it.
        let sorted: BTreeSet<&Path> = places.iter().map(PathBuf::as_path).collect();
        let is_around = |question: &Question| {
            let Some(path) = path_of(question).map(|path| self.place(path)) else { return false };
            let is_of_tree = matches!(question, Question::Tree(_));
            dirs.contains(&path)
                || path.ancestors().any(|above| sorted.contains(above))
                || is_of_tree && sorted.range(path.as_path()..).next().is_some_and(|place| place.starts_with(&path))
        };
        let questions: Vec<Question> = all.answers.keys().filter(|question| is_around(question)).cloned().collect();
        for question in &questions {
            let at = SystemTime::now();
            all.answer(question.clone(), self.answer_alone(question), at, &self.places);
        }
        *self.all.borrow_mut() = Some(all);
        Write { places, dirs, questions }
    }

    /// Takes what is there now as what the engine left there ([`World::begins_to_write`]).
    pub fn wrote(&self, write: Write) {
        if let Some(all) = &mut *self.all.borrow_mut() {
            for path in &write.places {
                all.is_there_now(path);
                all.is_left(path, true);
            }
        }
        self.wrote_around(write);
    }

    /// The same after [`World::begins_to_fill`]. `came` has each place to which the engine was the first to bring something, with what
    /// that was right after it.
    pub fn filled(&self, write: Write, came: impl IntoIterator<Item = (PathBuf, Metadata)>) {
        if let Some(all) = &mut *self.all.borrow_mut() {
            came.into_iter().for_each(|(path, there)| all.is_filled(path, &there));
        }
        self.wrote_around(write);
    }

    /// Takes what the directories around these places are now, and what they hold, as what the engine left there.
    fn wrote_around(&self, write: Write) {
        let Some(mut all) = self.all.borrow_mut().take() else { return };
        write.dirs.iter().for_each(|dir| all.is_there_now(dir));
        for question in write.questions {
            let at = SystemTime::now();
            let answer = self.answer_alone(&question);
            all.answers.insert(question, (answer, at));
        }
        *self.all.borrow_mut() = Some(all);
    }

    /// The answer of now, for which no look that is kept serves, and which leaves none.
    fn answer_alone(&self, question: &Question) -> Option<Answer> {
        let looks = self.looks.borrow_mut().take();
        let answer = self.answer_now(question);
        *self.looks.borrow_mut() = looks;
        answer
    }

    /// The engine puts outputs at these paths next, while no unit runs, and writes nothing else in the project. So of the
    /// looks that are kept only those go that are at these paths, above them or below them, and the others serve on.
    ///
    /// The path does not tell all: a link or a mount can lead to the output by another path. So whoever uses these looks
    /// after this compares each answer once more before the result of the run stands ([`World::end_looks`]). And their moment
    /// is from before the write, so what was put back is a change since then: they serve to keep units, and not one that runs.
    pub fn puts(&self, all_at: &[PathBuf]) {
        let Some(looks) = &mut *self.looks.borrow_mut() else { return };
        let all = &mut *self.all.borrow_mut();
        let mut by_path = looks.by_path.take().unwrap_or_else(|| ByPath::of(self.root(), looks));
        looks.number = self.next();
        // One can lead through this path by a link, which its own path does not tell.
        looks.ways.clear();
        looks.anew.iter_mut().for_each(Map::clear);
        for Seen { paths, questions } in by_path.take(all_at) {
            for path in paths {
                for (follow, there) in [false, true].into_iter().zip(&mut looks.there) {
                    if let Some(look) = there.remove(bytes(&path))
                        && let Some(all) = &mut *all
                    {
                        all.look(bytes(&path).to_vec(), follow, look);
                    }
                }
                looks.links.remove(bytes(&path));
            }
            for question in questions {
                if let Some((answer, _, Some(at), _)) = looks.answers.remove(&question)
                    && let Some(all) = &mut *all
                {
                    all.answer(question.clone(), answer, at, &self.places);
                }
                looks.gone.push((looks.number, question));
            }
        }
        looks.by_path = Some(by_path);
        looks.put.extend(all_at.iter().map(|at| (looks.number, at.clone())));
    }

    /// Whether the engine put an output in its place since the looks began that are kept.
    pub fn has_put(&self) -> bool {
        self.looks.borrow().as_ref().is_some_and(|looks| !looks.put.is_empty())
    }

    /// The questions whose answers went since the kept looks had this number, while each other answer stayed. `None` where
    /// they never had it, so that nothing stayed.
    pub fn gone_since(&self, number: u64) -> Option<Vec<Question>> {
        let looks = self.looks.borrow();
        let looks = looks.as_ref().filter(|looks| looks.first <= number)?;
        Some(looks.gone.iter().filter(|(then, _)| *then > number).map(|(_, question)| question.clone()).collect())
    }

    /// Where the engine put outputs since the kept looks had this number, and wrote nothing else. `None` where they never had
    /// it: then anything can have been written.
    pub fn put_since(&self, number: u64) -> Option<Vec<PathBuf>> {
        let looks = self.looks.borrow();
        let looks = looks.as_ref().filter(|looks| looks.first <= number)?;
        Some(looks.put.iter().filter(|(then, _)| *then > number).map(|(_, path)| path.clone()).collect())
    }

    /// Forgets all looks, as [`World::moved`]. Where they served on after an output was put back, gives each of their answers
    /// about what the file system holds, to be compared with what is so now.
    pub fn end_looks(&self) -> Vec<(Question, Option<Answer>)> {
        let looks = self.looks.borrow_mut().take();
        let is_on_disk = |question: &Question| {
            path_of(question).is_some() || matches!(question, Question::Program(_) | Question::OnPath(_))
        };
        let answers = looks.iter().filter(|looks| !looks.put.is_empty()).flat_map(|looks| &looks.answers);
        let answers = answers.filter(|(question, _)| is_on_disk(question));
        let answers = answers.map(|(question, (answer, ..))| (question.clone(), answer.clone())).collect();
        if let (Some(all), Some(looks)) = (&mut *self.all.borrow_mut(), looks) {
            all.take(looks, &self.places);
        }
        answers
    }

    /// The time, and a later one each time that somebody asks: which of a look and a read came first is told by it. A clock that was
    /// put back by less than [`TICK`] counts as right ([`Moment::is_lost`]), so this goes on from the last time then.
    pub(crate) fn now(&self) -> SystemTime {
        let (now, last) = (SystemTime::now(), self.last_time.get());
        let is_behind = last.duration_since(now).is_ok_and(|by| by <= TICK);
        let now = if is_behind { last + Duration::from_nanos(1) } else { now };
        self.last_time.set(now);
        now
    }

    /// What is at a path, with a link at the end followed where `follow` says so.
    fn there(&self, path: &Path, follow: bool) -> io::Result<Metadata> {
        self.looked(path, follow).map(|(there, _)| there)
    }

    /// The same, with the time right before the look.
    fn looked(&self, path: &Path, follow: bool) -> io::Result<(Metadata, SystemTime)> {
        let fresh = self.fresh.get();
        let mut is_kept = false;
        if let Some(looks) = &*self.looks.borrow()
            && let Some((kept, at, _)) = looks.there[usize::from(follow)].get(bytes(path))
        {
            if fresh.is_none_or(|fresh| *at >= fresh) {
                return kept.clone().map(|there| (there, *at)).map_err(io::Error::from);
            }
            is_kept = true;
            self.anew.set(self.anew.get() + 1);
            if let Some((anew, at, _)) = looks.anew[usize::from(follow)].get(bytes(path))
                && fresh.is_some_and(|fresh| *at >= fresh)
            {
                return anew.clone().map(|there| (there, *at)).map_err(io::Error::from);
            }
        }
        // A look at the path itself that found no link found what is there for one who follows links too.
        if follow
            && let Some(looks) = &*self.looks.borrow()
            && let Some((kept, at, _)) = looks.there[0].get(bytes(path))
            && fresh.is_none_or(|fresh| *at >= fresh)
            && kept.as_ref().is_ok_and(|there| !there.is_symlink())
        {
            return kept.clone().map(|there| (there, *at)).map_err(io::Error::from);
        }
        let (once, again) = &mut *self.looked.borrow_mut();
        if !once.insert(number_of(path, follow)) {
            *again += 1;
        }
        let at = self.now();
        let found = if follow { fs::metadata(path) } else { fs::symlink_metadata(path) };
        // A look taken anew leaves the kept one in place, so that the decisions of this run see one look of each path. It is kept
        // beside that for whoever needs one from the same time on.
        let kept = || (found.as_ref().map(Clone::clone).map_err(io::Error::kind), at, at);
        match &mut *self.looks.borrow_mut() {
            Some(looks) if !is_kept => {
                looks.there[usize::from(follow)].insert(bytes(path).to_vec(), kept());
                if let Some(by_path) = &mut looks.by_path {
                    by_path.add_path(path);
                }
            }
            Some(looks) => drop(looks.anew[usize::from(follow)].insert(bytes(path).to_vec(), kept())),
            None => {
                if let Some(all) = &mut *self.all.borrow_mut() {
                    all.look(bytes(path).to_vec(), follow, kept());
                }
            }
        }
        found.map(|there| (there, at))
    }

    /// The path by which this directory was met first, where that is another one. A place is a name in a directory, and a mount
    /// gives a directory a second path of which nothing in its text says that it leads to the same: only device and inode do.
    /// `found` is what a look at it found, and `above` its path by the directory above it, where that one was met by another.
    ///
    /// A file system gives the number of a directory that is gone to a new one. So where two paths have the same, both are
    /// looked at once more.
    fn met_as(&self, dir: &Path, above: Option<PathBuf>, found: &Metadata) -> Option<PathBuf> {
        let mut met = self.met.borrow_mut();
        let number = dir_number(dir, found);
        let first = met.entry(number).or_insert_with(|| above.unwrap_or_else(|| dir.to_owned()));
        if first == dir {
            return None;
        }
        let is_still = |path: &Path| {
            fs::symlink_metadata(path).is_ok_and(|there| there.is_dir() && dir_number(path, &there) == number)
        };
        if is_still(first) && is_still(dir) {
            return Some(first.clone());
        }
        dir.clone_into(first);
        None
    }

    /// Where a link leads.
    fn read_link(&self, path: &Path) -> Option<PathBuf> {
        let is_fresh = self.fresh.get().is_some();
        if let Some(looks) = &*self.looks.borrow()
            && let Some(kept) = looks.links.get(bytes(path))
        {
            if !is_fresh {
                return kept.clone();
            }
            let found = read_link(path).ok();
            if found != *kept {
                self.anew.set(self.anew.get() + 1);
            }
            return found;
        }
        let found = read_link(path).ok();
        if let Some(looks) = &mut *self.looks.borrow_mut() {
            looks.links.insert(bytes(path).to_vec(), found.clone());
            if let Some(by_path) = &mut looks.by_path {
                by_path.add_path(path);
            }
        }
        found
    }

    /// The way of this directory by the looks that are kept, where it was worked out from them. Not where a look has to be
    /// taken anew ([`World::anew_since`]).
    fn way_of(&self, dir: &Path) -> Option<Option<Rc<Way>>> {
        let looks = self.looks.borrow();
        looks.as_ref().filter(|_| self.fresh.get().is_none())?.ways.get(bytes(dir)).cloned()
    }

    /// Keeps the way of this directory for as long as these looks. False where none are kept.
    fn keep_way(&self, dir: &Path, way: &Option<Rc<Way>>) -> bool {
        let mut looks = self.looks.borrow_mut();
        let Some(looks) = looks.as_mut().filter(|_| self.fresh.get().is_none()) else { return false };
        looks.ways.insert(bytes(dir).to_vec(), way.clone());
        true
    }

    /// Runs `see` with each look that was kept from before `time` taken anew. What is kept for a later run, such as a layer,
    /// pairs an answer of the plug-in with what the engine found of what that rests on: the plug-in read after it was asked,
    /// so a look from before then shows nothing of an edit in between (contract, draft 29). `None` uses all kept looks.
    pub fn anew_since<R>(&self, time: Option<SystemTime>, see: impl FnOnce() -> R) -> R {
        let was = self.fresh.replace(time);
        let seen = see();
        self.fresh.set(was);
        seen
    }

    /// Takes the places that a plug-in names.
    pub fn name_places(&mut self, named: BTreeMap<String, String>) -> Result<()> {
        self.places.name(named)
    }

    /// Where each place is.
    pub fn places(&self) -> &Places {
        &self.places
    }

    /// Says what the client accepts ([`Question::Accepted`]). A record that rests on something else that was accepted when it
    /// was made does not hold.
    pub fn accepting(mut self, accepted: Vec<String>) -> Self {
        self.accepted = accepted;
        self
    }

    /// Says how the plug-in is started: which variables it gets beside `PATH`, or `None` where it gets all, and its command.
    pub fn starting(mut self, given: Option<Vec<String>>, command: Vec<OsString>) -> Self {
        (self.given, self.command) = (given, command);
        self
    }

    /// Says with which key the values of variables are hidden, where the host has one, and which of its own hold no secret.
    /// An engine takes the key of its store where the host has none.
    pub fn hiding(mut self, key: Option<Key>, plain: Vec<String>) -> Self {
        self.hidden = key.map_or_else(OnceCell::new, |key| Hidden::new(key, plain.clone()).into());
        self.plain = plain;
        self
    }

    /// Names the directories of the host's own cache, into which it puts symbolic links in place of outputs that are files:
    /// a checkout. Such a link is no result of a unit, and the engine puts its output back over it.
    pub fn checking_out(mut self, dirs: Vec<PathBuf>) -> Self {
        let real: Vec<PathBuf> = dirs.iter().filter_map(|dir| fs::canonicalize(dir).ok()).collect();
        self.checkouts = dirs.into_iter().map(|dir| dir.components().collect()).chain(real).collect();
        self
    }

    /// Takes this key where the host named none.
    pub(crate) fn hide_with(&self, key: impl FnOnce() -> Result<Key>) -> Result<()> {
        if self.hidden.get().is_none() {
            let _ = self.hidden.set(Hidden::new(key()?, self.plain.clone()));
        }
        Ok(())
    }

    /// This answer as it may go into a store: without the value where the question is about a variable or the arguments. An
    /// answer that already stands for a value with this key, as a host carries a run's answer into a record, stays as it is.
    pub fn hide(&self, question: &Question, answer: Answer) -> Result<Answer> {
        let (Some(name), Answer::Found(value)) = (hidden::name_of(question), &answer) else { return Ok(answer) };
        // Without an engine there is no store to have a key of, and nothing that it could be the same as.
        self.hide_with(Key::random)?;
        let hidden = self.hidden.get().map(|hidden| {
            if hidden.stands_for_a_value(name, value) { value.clone() } else { hidden.value(name, value) }
        });
        Ok(hidden.map_or(Answer::Unknown, Answer::Found))
    }

    /// The variables that the plug-in gets beside `PATH`, or `None` where it gets all.
    pub fn given(&self) -> Option<&[String]> {
        self.given.as_deref()
    }

    /// Keeps other engines out of this directory for as long as the lock lives. They would write the same outputs.
    pub fn lock(&self) -> Result<File> {
        let root = self.opened()?;
        self.wait_for(|| root.try_lock())?;
        Ok(root)
    }

    /// The same, but none where another engine is here now.
    pub fn lock_if_alone(&self) -> Result<Option<File>> {
        let root = self.opened()?;
        Ok(self.is_free(root.try_lock())?.then_some(root))
    }

    /// Lets in those that take the lock in this way too: each asks for its units ([`crate::plugin::Plugin::claim`]). Where nobody
    /// else is here, `alone` comes first, and nobody else comes in until it ends.
    ///
    /// The directory is opened once for both. A program that another thread starts has all that this process has open until it
    /// runs its own code, so a lock that is let go by closing its file can live on there, and would keep out this engine too.
    pub fn lock_beside<T>(&self, alone: impl FnOnce() -> Result<T>) -> Result<(File, Option<T>)> {
        let root = self.opened()?;
        self.wait_for(|| root.try_lock_shared())?;
        let did = if self.is_free(root.try_lock())? { Some(alone()?) } else { None };
        // Also where it could not be made stronger, since it can be lost then.
        self.wait_for(|| root.try_lock_shared())?;
        Ok((root, did))
    }

    fn opened(&self) -> Result<File> {
        File::open(self.root()).on(self.root().display())
    }

    fn is_free(&self, lock: std::result::Result<(), TryLockError>) -> Result<bool> {
        match lock {
            Ok(()) => Ok(true),
            Err(TryLockError::WouldBlock) => Ok(false),
            Err(TryLockError::Error(error)) => Err(error).on(self.root().display()),
        }
    }

    /// An engine that was killed can still have its lock for a moment, in a program that it was just starting.
    fn wait_for(&self, lock: impl Fn() -> std::result::Result<(), TryLockError>) -> Result<()> {
        for pause in PAUSES {
            if self.is_free(lock())? {
                return Ok(());
            }
            std::thread::sleep(Duration::from_millis(pause));
        }
        if self.is_free(lock())? {
            return Ok(());
        }
        Err(Error::new(format!("another engine works in {}", self.root().display())))
    }

    /// Takes what an earlier engine saw, as the store has it.
    pub fn remember(&self, stamps: Stamps) {
        self.seen.borrow_mut().take(stamps);
    }

    /// Notes the content of the output file at `path`, which the store has just read whole to keep it, for the stamp of this look
    /// at it, which the caller found had not changed since before the unit's line ([`crate::clock::Said::is_before`]): the read
    /// came after that line, so it is one of this stamp, and the next run needs none. Where one read of a file that has just been
    /// written is not enough ([`nobody_stands_after`]), the next run reads it too.
    pub fn kept(&self, path: &Path, there: &Metadata, content: &str) {
        let (stamp, content) = (Stamp::of(there), content.to_owned());
        let mut seen = self.seen.borrow_mut();
        match nobody_stands_after(path) {
            Some(0) => drop(seen.files.insert(path.to_owned(), Known::content(stamp, content))),
            Some(_) => return,
            None => {
                let once = ReadOnce { stamp, content, at: millis(SystemTime::now()) };
                if !seen.take_once(path.to_owned(), once) {
                    return;
                }
            }
        }
        self.learned.set(true);
    }

    /// Takes what somebody else saw since then, which the store does not have.
    pub fn learn(&self, stamps: Stamps) {
        self.learned.set(true);
        self.remember(stamps);
    }

    /// Takes what a plug-in read whole for a unit ([`crate::message::Ran::read`]): each file as one that this one read itself,
    /// where the rules of its own reads let it keep what was read for that stamp ([`World::known`]). The stamp was the same
    /// before and after the read; nobody had the file open for writing; it changed long enough before the moment of the read
    /// that a later write moves the stamp ([`crate::clock::is_young`]); it is no file that the host keeps open and never reads;
    /// it is on no file system that the kernel makes up; and that nobody had it open says enough there ([`nobody_stands_after`]).
    /// Each other one it reads itself, where a question asks about it. Where only two reads say enough, this was the first.
    /// Only a look of its own says whether a file still has that stamp, and what is taken here is never one. Where this one knows
    /// another content for the same stamp, it forgets both and reads the file again. A part that is not as the engine writes it
    /// fails, naming the file.
    pub fn learn_read(&self, read: &[crate::message::Read]) -> std::result::Result<(), String> {
        let now = SystemTime::now();
        let (mut files, mut once) = (HashMap::with_capacity(read.len()), HashMap::new());
        for one in read {
            let digest = one.content.strip_suffix(" x").unwrap_or(&one.content);
            if digest.len() != 64 || !digest.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f')) {
                return Err(format!("{}: {:?} is no content of a file as the engine writes it", one.path, one.content));
            }
            let (before, after) = (Stamp::given(&one.before), Stamp::given(&one.after));
            if !before.is_file() {
                return Err(format!("{}: its stamp is of no file, with the mode {:o}", one.path, before.mode));
            }
            if (before.mode & 0o100 != 0) != (digest.len() < one.content.len()) {
                let what = "says otherwise than its mode whether it may be executed";
                return Err(format!("{}: {:?} {what}, {:o}", one.path, one.content, before.mode));
            }
            let at = (SystemTime::UNIX_EPOCH + Duration::from_nanos(one.at)).min(now);
            let path = self.place(&one.path);
            let is_made_up =
                || Some(before.file.0) != self.device() && path.canonicalize().is_ok_and(|real| is_made_up(&real));
            if before != after
                || one.written_to
                || crate::clock::is_young(before.changed, at)
                || is_never_opened(&path)
                || is_made_up()
            {
                continue;
            }
            let content = one.content.clone();
            match nobody_stands_after(&path) {
                Some(age) => {
                    let is_enough = age == 0
                        || !crate::clock::is_since(before.changed, at - Duration::from_millis(age.unsigned_abs()));
                    if is_enough {
                        files.insert(path, Known::content(before, content));
                    }
                }
                // Nobody says when that read was over. It was by now.
                None => drop(once.insert(path, ReadOnce { stamp: before, content, at: millis(now) })),
            }
        }
        let mut differ = Vec::new();
        let seen = self.seen.borrow();
        for (path, known) in &mut files {
            let Some(was) = seen.files.get(path).filter(|was| self.latest(was.stamp) == known.stamp) else { continue };
            if was.content.is_some() && was.content != known.content {
                differ.push(path.clone());
            }
            known.may = was.may;
        }
        drop(seen);
        for path in &differ {
            files.remove(path);
            self.seen.borrow_mut().files.remove(path);
            self.learned.set(true);
        }
        if !files.is_empty() || !once.is_empty() {
            self.learn(Stamps { files, once, ..Stamps::default() });
        }
        Ok(())
    }

    /// What this one saw, with what it took.
    pub fn seen(&self) -> Ref<'_, Stamps> {
        self.settle_names();
        self.seen.borrow()
    }

    /// Whether this one took a stamp that it did not remember. Where not, [`World::seen`] is what the store has.
    pub fn learned(&self) -> bool {
        self.settle_names();
        self.learned.get()
    }

    /// Where the path of a question is.
    pub fn place(&self, path: &str) -> PathBuf {
        self.root().join(path)
    }

    /// Whether this is one of these questions.
    pub fn answers(question: &Question) -> bool {
        !matches!(
            question,
            Question::Output(..)
                | Question::Made(())
                | Question::Units(_)
                | Question::Asks(_)
                | Question::MayKeep(_)
                | Question::Own(..)
                | Question::View(_)
        )
    }

    /// Today's answer, or `None` where the question is not one of these.
    pub fn answer(&self, question: &Question) -> Option<Answer> {
        let _span = Span::new(Class::Look);
        let count = self.foreseen.borrow().count;
        // An answer that is kept can rest on what was read of such a file before the last unit ended.
        let is_anew = self.is_after.get() && !self.held.borrow().is_empty();
        let looks = self.looks.borrow();
        let kept = looks.as_ref().filter(|_| !is_anew).and_then(|looks| looks.answers.get(question).cloned());
        drop(looks);
        // An answer from before an output was foreseen to be put back holds where it is not about that output.
        if let Some((kept, of, ..)) = kept
            && (of == count || !self.is_about_foreseen(question, of))
        {
            if of != count
                && let Some(looks) = &mut *self.looks.borrow_mut()
                && let Some(one) = looks.answers.get_mut(question)
            {
                one.1 = count;
            }
            self.answered_again.set(self.answered_again.get() + 1);
            return kept;
        }
        // The answer to this one is found without a look that is kept.
        if self.all.borrow().is_some()
            && let Question::Link(path) = question
        {
            drop(self.there(&self.place(path), false));
        }
        let at = is_of_entries(question).then(SystemTime::now);
        self.read_by_look.set(None);
        let found = self.answer_now(question);
        let by_look = self.read_by_look.take().filter(|_| matches!(question, Question::File(_)));
        let after = AfterRead { read: by_look.unwrap_or_else(|| self.now()), is: None };
        if let Some(looks) = &mut *self.looks.borrow_mut() {
            looks.answers.insert(question.clone(), (found.clone(), count, at, after));
            if let Some(by_path) = &mut looks.by_path {
                by_path.add_question(question);
            }
        } else if let (Some(all), Some(at)) = (&mut *self.all.borrow_mut(), at) {
            all.answer(question.clone(), found.clone(), at, &self.places);
        }
        found
    }

    /// Whether the content of the file at this path is known by its stamp.
    #[cfg(test)]
    pub(crate) fn remembers(&self, path: &str) -> bool {
        self.seen.borrow().files.get(&self.place(path)).is_some_and(|known| known.content.is_some())
    }

    /// [`World::answer`], for a unit that ended: a file that somebody has open for writing is read once more, where that was not
    /// done since the last unit ended. Its stamp does not say whether it holds what it held before that unit began.
    pub fn answer_after(&self, question: &Question) -> Option<Answer> {
        let before = self.is_after.replace(true);
        let found = self.answer(question);
        self.is_after.set(before);
        found
    }

    /// The files that somebody had open for writing when they were read last, in this run or status.
    pub fn held_open(&self) -> Vec<PathBuf> {
        self.held.borrow().keys().cloned().collect()
    }

    fn answer_now(&self, question: &Question) -> Option<Answer> {
        self.answer_through(question, LINKS)
    }

    /// [`World::answer_now`], where a link that the start of the run puts leads to the place that this question is about
    /// again, as many as `links` times.
    fn answer_through(&self, question: &Question, links: u32) -> Option<Answer> {
        if !self.foreseen.borrow().is_empty() {
            match self.foreseen_answer(question) {
                Overlay::Disk => {}
                Overlay::Is(answer) => return Some(answer),
                // The kernel stops after as many links, and the question has no answer then.
                Overlay::Again(_) if links == 0 => return Some(Answer::Unknown),
                Overlay::Again(again) => return self.answer_through(&again, links - 1),
                Overlay::Untold(unit) => {
                    self.foreseen.borrow_mut().untell(question, unit.as_deref());
                    return Some(Answer::Unknown);
                }
            }
        }
        let found = match question {
            Question::File(path) => self.file(&self.place(path)),
            Question::Link(path) => link(&self.place(path)),
            Question::Dir(path) => dir(&self.place(path), &[]),
            Question::DirWithout(path, names) => dir(&self.place(path), names),
            Question::OthersIn(path, names) => match dir(&self.place(path), names) {
                Err(error) if error.kind() == ErrorKind::NotFound => match fs::symlink_metadata(self.place(path)) {
                    Ok(there) if there.is_symlink() => Err(error), // it leads nowhere, and is something
                    Err(error) if !is_answer(&error) => Err(error),
                    _ => Ok(digest(&[])),
                },
                found => found,
            },
            Question::May(path, what) => return Some(self.right(&self.place(path), what)),
            Question::Tree(path) => {
                let place = self.place(path);
                // `content` reads a link in a tree as a link and follows none, so each file of it is on a made-up file
                // system where the tree is. The time comes before each look at a file of it.
                let is_made_up = can_be_made_up(&place);
                let looked = SystemTime::now();
                content_where(&place, &mut |object, there| self.member(object, there, looked, is_made_up))
                    .map_err(|unread| unread.error)
            }
            Question::Variable(name) => {
                return Some(self.hide(question, self.variable(name)).unwrap_or(Answer::Unknown));
            }
            Question::Variables(()) => return Some(variables(&environment(self.given.as_deref(), self.root()))),
            Question::Arguments(()) => {
                return Some(self.hide(question, arguments(&self.command)).unwrap_or(Answer::Unknown));
            }
            Question::Host(name) => {
                let now = host(name);
                self.hosts.borrow_mut().entry(name.clone()).or_insert_with(|| now.clone());
                return Some(now);
            }
            Question::Accepted(what) if accept::takes(&self.accepted, what) => Ok(ACCEPTED.to_owned()),
            Question::Accepted(_) => return Some(Answer::Absent),
            Question::Place(name) => return Some(self.places.location(name).map_or(Answer::Absent, Answer::Found)),
            Question::Load(name) => return Some(self.loads.borrow().get(name).cloned().unwrap_or(Answer::Unknown)),
            Question::Program(name) => {
                self.on_path(name).and_then(|at| Ok(format!("{} {}", said(&at), self.file(&at)?)))
            }
            Question::OnPath(name) => self.on_path(name).map(|at| said(at.strip_prefix(self.root()).unwrap_or(&at))),
            Question::Output(..)
            | Question::Made(())
            | Question::Units(_)
            | Question::Asks(_)
            | Question::MayKeep(_)
            | Question::Own(..)
            | Question::View(_) => return None,
        };
        Some(match found {
            Ok(text) => Answer::Found(text),
            Err(error) if error.kind() == ErrorKind::NotFound => Answer::Absent,
            Err(error) if error.kind() == ErrorKind::NotADirectory => Answer::Found(NO_DIRECTORY.to_owned()),
            // It is there, and whoever asks is refused. A tree or a program is refused where any part of it is, and then
            // nothing would show that another part changed.
            Err(error)
                if error.kind() == ErrorKind::PermissionDenied
                    && !matches!(question, Question::Tree(_) | Question::Program(_)) =>
            {
                Answer::Found(REFUSED.to_owned())
            }
            Err(error) => {
                if error.kind() == ErrorKind::ResourceBusy {
                    self.not_read.borrow_mut().insert(question.clone(), error.to_string());
                }
                Answer::Unknown
            }
        })
    }

    /// Why what this question asks about was there and not read when it was looked at, so that it has no answer.
    pub fn why_not_read(&self, question: &Question) -> Option<String> {
        self.not_read.borrow().get(question).cloned()
    }

    /// Foresees that `unit` puts back at the place `at` what `entries` say, each by its path below it: from now on until
    /// [`World::forget_foreseen`], each answer about it is the one that the run finds after that. `false` where the place
    /// is in, or goes through, another place that is foreseen, which this can't tell.
    pub fn foresee(&self, at: &Path, unit: &str, entries: Vec<(PathBuf, Entry)>) -> bool {
        let (Some(parent), Some(name)) = (at.parent(), at.file_name()) else { return false };
        let (Reach::Disk(parent) | Reach::Out(parent)) = self.reach(parent, true) else { return false };
        let at = parent.join(name);
        if self.foreseen.borrow().root(&at).is_some() || self.foreseen.borrow().above(&at).next().is_some() {
            return false;
        }
        self.foreseen.borrow_mut().add(at, unit, entries);
        if let Some(looks) = &mut *self.looks.borrow_mut() {
            looks.number = self.next();
        }
        true
    }

    /// Foresees what the start of a run writes before any unit ([`START`]), each at the path where its entry stands: from
    /// now on until [`World::forget_foreseen`], each answer about such a place, about what is below it or about a directory
    /// above it, is the one that the run finds after the start. A path below another one that is given is in what that one
    /// leaves there, and one below a path that is gone is in a directory that the start makes there: so the start makes the
    /// directories on the way to what it puts. The content of each file comes from the file that it is a copy of, as the
    /// run finds it, which is there now; nothing that the host says of a content is taken.
    ///
    /// The run can also put things in each directory of `writable`, whose owner write bit the start sets: what is in it
    /// stays as the start leaves it ([`World::foresee_writable`]).
    ///
    /// Fails where such a file can't be read, and where a place is in, or goes through, a place that is foreseen already:
    /// nobody could say what lies there then.
    pub fn foresee_start(&self, puts: Vec<(PathBuf, StartPut)>, writable: Vec<PathBuf>) -> Result<()> {
        for dir in writable {
            self.foresee_writable(dir);
        }
        let given: BTreeMap<PathBuf, StartPut> = puts.into_iter().collect();
        // In the order of their parts, each path below a path comes right after it.
        let mut roots: Vec<&Path> = Vec::new();
        for path in given.keys() {
            if !roots.last().is_some_and(|root| path.starts_with(root)) {
                roots.push(path);
            }
        }
        let looked = SystemTime::now();
        for root in roots {
            let mut entries = Vec::new();
            self.start_entry(root, PathBuf::new(), &given, looked, &mut entries).on(root.display())?;
            if !self.foresee(root, START, entries) {
                return Err(Error::new(format!(
                    "{}: what the start of the run writes there can't be foreseen: it is in a place that is foreseen \
                     already",
                    root.display()
                )));
            }
        }
        Ok(())
    }

    /// Adds what the start leaves at `at` and below it to `entries`, by its path `below` the place of what it writes, and
    /// gives its content as a list of a directory has it; `None` where nothing is there.
    fn start_entry(
        &self,
        at: &Path,
        below: PathBuf,
        given: &BTreeMap<PathBuf, StartPut>,
        looked: SystemTime,
        entries: &mut Vec<(PathBuf, Entry)>,
    ) -> io::Result<Option<Vec<u8>>> {
        let mut names: Vec<&OsStr> = given
            .range(at.to_owned()..)
            .take_while(|(path, _)| path.starts_with(at))
            .filter_map(|(path, _)| path.strip_prefix(at).ok()?.iter().next())
            .collect();
        names.dedup();
        Ok(match given.get(at) {
            Some(StartPut::File(from, runs)) => {
                let there = fs::metadata(from)?;
                let content = self.member(Object::File(from), &there, looked, false)? + if *runs { " x" } else { "" };
                entries.push((below, Entry::File(content.clone())));
                Some(content.into_bytes())
            }
            Some(StartPut::Link(to)) => {
                entries.push((below, Entry::Link(to.clone())));
                Some([LINK, to].concat())
            }
            Some(StartPut::Gone) if names.is_empty() => {
                entries.push((below, Entry::Gone));
                None
            }
            // A directory: one that the start puts, or makes on the way to what it puts.
            Some(StartPut::Gone | StartPut::Dir) | None => {
                let (mut list, mut kinds) = (Vec::new(), Vec::new());
                for name in names {
                    let inside = self.start_entry(&at.join(name), below.join(name), given, looked, entries)?;
                    if let Some(content) = inside {
                        add(&mut list, name.as_bytes());
                        add(&mut list, &content);
                        kinds.push((name.as_bytes().to_vec(), kind_in_list(&content)));
                    }
                }
                let content = format!("tree {}", digest(&list));
                entries.push((below, Entry::Tree(content.clone(), kinds)));
                Some(content.into_bytes())
            }
        })
    }

    /// Foresees that the run makes this directory writable, as it puts back a file in it.
    pub fn foresee_writable(&self, dir: PathBuf) {
        self.foreseen.borrow_mut().writable.insert(dir);
    }

    /// The directories that the run is foreseen to make writable.
    pub fn foreseen_writable(&self) -> BTreeSet<PathBuf> {
        self.foreseen.borrow().writable.clone()
    }

    /// The unit whose output that is put back left the answer to this question untold, where one did.
    pub fn untold(&self, question: &Question) -> Option<String> {
        self.foreseen.borrow().untold.get(question).cloned()
    }

    /// Whether anything is foreseen to be put back now.
    pub fn is_foreseeing(&self) -> bool {
        !self.foreseen.borrow().is_empty()
    }

    /// The unit whose output, foreseen to be put back, the answer to this question rests on, where it does. Not the start of
    /// the run: the host answers its own questions from what the start writes.
    pub fn foreseen_by(&self, question: &Question) -> Option<String> {
        self.foreseen_by_through(question, LINKS)
    }

    fn foreseen_by_through(&self, question: &Question, links: u32) -> Option<String> {
        match self.foreseen_answer(question) {
            Overlay::Disk => None,
            Overlay::Untold(Some(unit)) if unit != START => Some(unit),
            Overlay::Again(again) if links > 0 => self.foreseen_by_through(&again, links - 1),
            Overlay::Is(_) | Overlay::Untold(_) | Overlay::Again(_) => {
                let reach = match question {
                    Question::Link(path) => self.reach(&self.place(path), false),
                    Question::File(path)
                    | Question::Dir(path)
                    | Question::DirWithout(path, _)
                    | Question::OthersIn(path, _)
                    | Question::May(path, _)
                    | Question::Tree(path) => self.reach(&self.place(path), true),
                    _ => Reach::Untold,
                };
                self.foreseen.borrow().unit_besides_start(&reach).map(str::to_owned)
            }
        }
    }

    /// Forgets all that was foreseen, and each answer that rested on it.
    pub fn forget_foreseen(&self) {
        if self.foreseen.borrow().is_empty() {
            *self.foreseen.borrow_mut() = Foreseen::default();
            return;
        }
        let looks = self.looks.borrow();
        let kept: Vec<Question> = looks.iter().flat_map(|looks| looks.answers.keys().cloned()).collect();
        drop(looks);
        let about: Vec<Question> = kept.into_iter().filter(|question| self.is_about_foreseen(question, 0)).collect();
        if let Some(looks) = &mut *self.looks.borrow_mut() {
            about.iter().for_each(|question| drop(looks.answers.remove(question)));
            looks.answers.values_mut().for_each(|answer| answer.1 = 0);
            looks.number = self.next();
        }
        *self.foreseen.borrow_mut() = Foreseen::default();
    }

    /// Whether the answer to this question may rest on what is foreseen to be put back. `_from` is the count of what was
    /// foreseen when it was found; each place is looked at again, which is no more than a look at the disk that is kept.
    fn is_about_foreseen(&self, question: &Question, _from: u64) -> bool {
        !matches!(self.foreseen_answer(question), Overlay::Disk)
    }

    /// The answer to a question as the run finds it once the outputs that are foreseen to be put back are there, and what the
    /// start of the run writes.
    fn foreseen_answer(&self, question: &Question) -> Overlay {
        let (path, follow) = match question {
            Question::File(path)
            | Question::Dir(path)
            | Question::DirWithout(path, _)
            | Question::OthersIn(path, _)
            | Question::May(path, _)
            | Question::Tree(path) => (path, true),
            Question::Link(path) => (path, false),
            Question::Program(name) | Question::OnPath(name) => {
                let path = std::env::var_os("PATH").unwrap_or_default();
                for dir in std::env::split_paths(&path) {
                    let reach = self.reach(&self.root().join(dir).join(name), true);
                    let foreseen = self.foreseen.borrow();
                    let is_disk = matches!(&reach, Reach::Disk(at) if foreseen.above(at).next().is_none());
                    if !is_disk {
                        return Overlay::Untold(foreseen.unit_of(&reach).map(str::to_owned));
                    }
                }
                return Overlay::Disk;
            }
            _ => return Overlay::Disk,
        };
        let reach = self.reach(&self.place(path), follow);
        let foreseen = self.foreseen.borrow();
        let unit = || foreseen.unit_of(&reach).map(str::to_owned);
        match &reach {
            Reach::Untold => Overlay::Untold(None),
            // The same question about where the path leads: the one asked goes through a place that is not there yet.
            Reach::Out(at) => about(question, at).map_or(Overlay::Untold(None), Overlay::Again),
            Reach::Below(root, names) => match foreseen.answer_below(question, root, names) {
                Answered::Is(answer) => Overlay::Is(answer),
                Answered::Untold => Overlay::Untold(unit()),
                Answered::Again(to) => about(question, &to).map_or_else(|| Overlay::Untold(unit()), Overlay::Again),
            },
            Reach::Disk(at) if foreseen.above(at).next().is_none() => Overlay::Disk,
            // A directory on the way to an output that is put back, which the run makes where it is not there, or one above
            // what the start removes, which the start leaves as it is.
            Reach::Disk(at) => {
                let puts = foreseen.above(at).any(|(root, _, _)| !foreseen.is_gone(root));
                // Where nobody could look, the disk is asked, and that has no answer either.
                let can_be_there = || self.there(at, false).map_or_else(|error| !is_answer(&error), |_| true);
                match question {
                    // The run makes it, or makes it writable, to put something there.
                    Question::May(..) if !puts => Overlay::Disk,
                    Question::May(..) if !foreseen.writable.contains(at) && can_be_there() => Overlay::Disk,
                    Question::May(..) => Overlay::Is(Answer::Found("yes".to_owned())),
                    Question::File(_) | Question::Link(_) if !puts || can_be_there() => Overlay::Disk,
                    Question::File(_) | Question::Link(_) => Overlay::Is(Answer::Found("directory".to_owned())),
                    Question::Dir(_) | Question::DirWithout(..) | Question::OthersIn(..) => {
                        let without = match question {
                            Question::DirWithout(_, without) | Question::OthersIn(_, without) => without.as_slice(),
                            _ => &[],
                        };
                        let on_disk = match names(at) {
                            Ok(entries) => entries
                                .iter()
                                .map(|entry| Ok((entry.file_name().into_vec(), kind(entry.file_type()?))))
                                .collect::<io::Result<Vec<_>>>(),
                            Err(error) if error.kind() == ErrorKind::NotFound => Ok(Vec::new()),
                            Err(error) => Err(error),
                        };
                        let Ok(on_disk) = on_disk else { return Overlay::Untold(unit()) };
                        let put: Vec<_> = foreseen
                            .above(at)
                            .filter_map(|(root, _, name)| {
                                let is_in = root.parent() == Some(at.as_path());
                                match (is_in, foreseen.is_gone(root)) {
                                    (true, true) => Some((name, None)),
                                    (true, false) => Some((name, Some(foreseen.kind_at(root)))),
                                    // What the start removes further below takes no directory on the way away.
                                    (false, true) => None,
                                    (false, false) => Some((name, Some("directory"))),
                                }
                            })
                            .collect();
                        Overlay::Is(listed_with(on_disk, &put, without))
                    }
                    // What only the start writes below it, which is all there before any unit.
                    Question::Tree(_) if foreseen.above(at).all(|(root, _, _)| foreseen.is_start(root)) => {
                        Overlay::Is(match self.tree_after_start(at, &foreseen) {
                            Ok(content) => Answer::Found(content),
                            Err(error) if error.kind() == ErrorKind::NotFound => Answer::Absent,
                            Err(error) if error.kind() == ErrorKind::NotADirectory => {
                                Answer::Found(NO_DIRECTORY.to_owned())
                            }
                            Err(_) => Answer::Unknown,
                        })
                    }
                    _ => Overlay::Untold(unit()),
                }
            }
        }
    }

    /// The content of the directory `dir` once the start of the run wrote what it writes below it, where nothing else is
    /// foreseen below it: what the disk has, but where the start writes.
    fn tree_after_start(&self, dir: &Path, foreseen: &Foreseen) -> io::Result<String> {
        let looked = SystemTime::now();
        let on_disk = match names(dir) {
            // The start makes a directory on the way to what it puts.
            Err(error)
                if error.kind() == ErrorKind::NotFound
                    && foreseen.above(dir).any(|(root, _, _)| !foreseen.is_gone(root)) =>
            {
                Vec::new()
            }
            found => found?,
        };
        let mut all: BTreeMap<Vec<u8>, Vec<u8>> = BTreeMap::new();
        for entry in on_disk {
            let path = entry.path();
            if foreseen.root(&path).is_some() {
                continue;
            }
            let content = if entry.file_type()?.is_symlink() {
                [LINK, fs::read_link(&path)?.as_os_str().as_bytes()].concat()
            } else if foreseen.above(&path).next().is_some() {
                self.tree_after_start(&path, foreseen)?.into_bytes()
            } else {
                content_where(&path, &mut |object, there| self.member(object, there, looked, false))
                    .map_err(|unread| unread.error)?
                    .into_bytes()
            };
            all.insert(entry.file_name().into_vec(), content);
        }
        for (root, _, name) in foreseen.above(dir) {
            if root.parent() == Some(dir) {
                match foreseen.entry(root) {
                    Some(Entry::File(content) | Entry::Tree(content, _)) => {
                        all.insert(name.to_vec(), content.clone().into_bytes());
                    }
                    Some(Entry::Link(to)) => {
                        all.insert(name.to_vec(), [LINK, to].concat());
                    }
                    Some(Entry::Gone) | None => {
                        all.remove(name);
                    }
                }
            } else if !all.contains_key(name) && !foreseen.is_gone(root) {
                let path = dir.join(OsStr::from_bytes(name));
                all.insert(name.to_vec(), self.tree_after_start(&path, foreseen)?.into_bytes());
            }
        }
        let mut list = Vec::new();
        for (name, content) in &all {
            add(&mut list, name);
            add(&mut list, content);
        }
        Ok(format!("tree {}", digest(&list)))
    }

    /// Where a path leads once the outputs that are foreseen to be put back are there, with a link at its end followed
    /// where `follow` says so. Each link on the way is read as the disk has it now. A `..` inside such an output goes up as
    /// the kernel goes: out of a directory, which at the place of the output leaves it ([`Reach::Out`]: the disk is asked
    /// where the path then leads); at what is no directory there, the path ends where [`Foreseen::answer_below`] ends it, as
    /// the kernel stops at the first part that is not there.
    fn reach(&self, path: &Path, follow: bool) -> Reach {
        let foreseen = self.foreseen.borrow();
        let mut rest: std::collections::VecDeque<OsString> = parts(path).collect();
        let (mut at, mut inside, mut links) = (PathBuf::from("/"), None::<(PathBuf, Vec<Vec<u8>>)>, LINKS);
        // Whether the path went up out of a place that is foreseen: the kernel finds its end only once that place is there.
        let mut left = false;
        while let Some(part) = rest.pop_front() {
            if part == "/" {
                (at, inside) = (PathBuf::from("/"), None);
                continue;
            }
            if part == ".." {
                if let Some((root, names)) = &mut inside {
                    // Nothing, a file or a link: the kernel goes no further up than that, or follows the link first.
                    if !matches!(foreseen.entry(&at), Some(Entry::Tree(..))) {
                        let mut names = std::mem::take(names);
                        names.push(part.into_vec());
                        names.extend(rest.drain(..).map(OsString::into_vec));
                        return Reach::Below(root.clone(), names);
                    }
                    // Out of the place itself, to what lies above it: the disk, or another place.
                    if names.pop().is_none() {
                        (inside, left) = (None, true);
                    }
                }
                at.pop();
                continue;
            }
            let next = at.join(&part);
            if let Some((_, names)) = &mut inside {
                names.push(part.into_vec());
                at = next;
                continue;
            }
            if foreseen.root(&next).is_some() {
                (at, inside) = (next.clone(), Some((next, Vec::new())));
                continue;
            }
            if foreseen.above(&next).next().is_some() || rest.is_empty() && !follow {
                at = next;
                continue;
            }
            match self.there(&next, false) {
                Ok(there) if there.file_type().is_symlink() => {
                    links -= 1;
                    let Some(to) = self.read_link(&next).filter(|_| links > 0) else { return Reach::Untold };
                    for part in parts(&to).collect::<Vec<_>>().into_iter().rev() {
                        rest.push_front(part);
                    }
                }
                Ok(_) => at = next,
                // Nothing that is put back can be below what is not there.
                Err(error) if !is_answer(&error) => return Reach::Untold,
                Err(_) if left => return Reach::Out(next),
                Err(_) => return Reach::Disk(next),
            }
        }
        match inside {
            Some((root, names)) => Reach::Below(root, names),
            None if left => Reach::Out(at),
            None => Reach::Disk(at),
        }
    }

    /// Looks from now on after each directory on the way to what this question asks about, so that [`World::since`] can tell
    /// one that only got an entry from one that was away for a while.
    pub fn watch_way(&self, question: &Question, at: Moment) {
        let (Question::Link(path)
        | Question::File(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::May(path, _)
        | Question::Tree(path)) = question
        else {
            return;
        };
        let place = self.place(path);
        let is_in_a_dir = matches!(question, Question::Link(_) | Question::File(_) | Question::May(..));
        let way = if is_in_a_dir { place.parent().unwrap_or(&place) } else { &place };
        if self.stays.borrow().has_way(way) {
            return;
        }
        let mut walk = Walk { world: self, moment: at, is_known: false, links: LINKS, is: Since::Same, puts: true };
        if walk.follow(self.root().to_owned(), Path::new(path), true).is_some() {
            self.stays.borrow_mut().put_way(way);
        }
    }

    /// How what the question asks is since a moment. `is_known` says that its answer was looked up at that moment and is the
    /// same now. That shows no more than that: what was not there may have come and gone, and nobody can tell. For what the
    /// kernel makes up when it is read it is all that can be known, and this then says [`Since::Same`].
    pub fn since(&self, question: &Question, moment: Moment, is_known: bool) -> Since {
        match self.after_read(question) {
            Since::Changed => Since::Changed,
            after => after.max(self.since_by_looks(question, moment, is_known)),
        }
    }

    /// No look from before an answer was read may vouch for that answer: whoever writes a file between the look and the read is not
    /// in the look, and what he wrote is in the answer. The look can be of the same question, or of another one about the same
    /// file, as of a tree and of a file in it, or of a file and a link to it. So the first time that somebody asks, what an answer
    /// rests on is walked by looks from after the read. Where they show more than the kept ones, that counts for as long as the
    /// answer is kept. One such look serves each answer that was read before it. Without looks that are kept, each look comes after
    /// the read anyway.
    ///
    /// What came after the look, was read, and went again leaves only a time by which nobody can tell. There the question is asked
    /// once more, and another answer is a change.
    fn after_read(&self, question: &Question) -> Since {
        let looks = self.looks.borrow();
        let Some((at, after)) = looks.as_ref().and_then(|looks| Some((looks.at, looks.answers.get(question)?.3)))
        else {
            return Since::Same;
        };
        drop(looks);
        // Where the clock was put back since the looks began, no time says which of a look and a read came first. The moment that
        // `since` is asked about can be from before the clock went ahead, and then it is not lost.
        if at.is_lost() {
            return self.since_by_looks(question, at, true);
        }
        // Where this is about an output that is still to be put back, no look tells anything, and `since` says so itself. Nothing
        // was looked at then, so nothing is kept for later either.
        if after.is.is_some() || self.is_foreseen(question) {
            return after.is.unwrap_or(Since::Same);
        }
        let walked = |from| self.anew_since(from, || self.since_by_looks(question, at, true));
        let given = self.anew.get();
        let later = walked(Some(after.read));
        let was_too_old = self.anew.get() != given;
        let is_another = || {
            let again = self.anew_since(Some(self.now()), || self.answer_now(question));
            let looks = self.looks.borrow();
            let was = looks.as_ref().and_then(|looks| looks.answers.get(question)).map(|(was, ..)| was);
            was != Some(&again)
        };
        let is = if later == Since::CannotTell && is_another() {
            Since::Changed
        } else if was_too_old && later > walked(None) {
            later
        } else {
            Since::Same // the kept looks say as much
        };
        if let Some(one) = self.looks.borrow_mut().as_mut().and_then(|looks| looks.answers.get_mut(question)) {
            one.3.is = Some(is);
        }
        is
    }

    /// Whether this is about an output that is still to be put back.
    fn is_foreseen(&self, question: &Question) -> bool {
        !self.foreseen.borrow().is_empty() && self.is_about_foreseen(question, 0)
    }

    fn since_by_looks(&self, question: &Question, moment: Moment, is_known: bool) -> Since {
        let _span = Span::new(Class::Look);
        // Each of these is the same for as long as this process runs.
        if let Question::Variable(_)
        | Question::Variables(())
        | Question::Arguments(())
        | Question::Accepted(_)
        | Question::Place(_)
        | Question::Load(_) = question
        {
            return Since::Same;
        }
        // What is foreseen to be put back is not there yet: no answer to it stays for later, as a layer would.
        if moment.is_lost() || self.is_foreseen(question) {
            return Since::CannotTell;
        }
        let mut walk = Walk { world: self, moment, is_known, links: LINKS, is: Since::Same, puts: false };
        match question {
            // An interface or a limit can change, and no time shows it.
            Question::Host(name) if self.hosts.borrow().get(name) == Some(&host(name)) => {}
            Question::Host(_) => walk.see(Since::Changed),
            Question::Link(path) => {
                let at = walk.follow(self.root().to_owned(), Path::new(path), false);
                // What is no link now can have been one: another name, and so a new time for the directory above too. A
                // directory was judged on the way.
                let is_new = |at: &Path| {
                    let is_another = |there: &Metadata| walk.is_another(there, || self.place(path));
                    !self
                        .there(at, false)
                        .is_ok_and(|there| there.is_symlink() || there.is_dir() || !is_another(&there))
                        && at.parent().is_none_or(|above| !self.there(above, false).is_ok_and(|it| !walk.changed(&it)))
                };
                if at.is_some_and(|at| is_new(&at)) {
                    walk.see(Since::CannotTell);
                }
            }
            Question::File(path)
            | Question::Dir(path)
            | Question::DirWithout(path, _)
            | Question::OthersIn(path, _)
            | Question::May(path, _)
            | Question::Tree(path) => {
                if let Some(at) = walk.follow(self.root().to_owned(), Path::new(path), true) {
                    self.look(question, &self.place(path), &at, &mut walk);
                }
            }
            Question::Program(name) | Question::OnPath(name) => {
                let path = std::env::var_os("PATH").unwrap_or_default();
                for dir in std::env::split_paths(&path) {
                    walk.links = LINKS;
                    let path = dir.join(name);
                    let Some(at) = walk.follow(self.root().to_owned(), &path, true) else { continue };
                    self.look(question, &self.root().join(path), &at, &mut walk);
                    if self.there(&at, true).is_ok_and(|there| there.is_file() && runs(&there)) {
                        break;
                    }
                }
            }
            _ => walk.see(Since::CannotTell),
        }
        walk.is
    }

    /// Whether what is at this very place is another one than at this moment, or something below it where `has_below` says so.
    /// How a path leads there does not count.
    pub(crate) fn is_new(&self, at: &Path, has_below: bool, moment: Moment) -> bool {
        let mut walk = Walk { world: self, moment, is_known: false, links: LINKS, is: Since::Same, puts: false };
        if has_below {
            walk.all(at, &Path::to_owned);
            return walk.is == Since::Changed;
        }
        self.there(at, false).map_or_else(|error| !is_answer(&error), |there| walk.is_another(&there, || at.to_owned()))
    }

    /// Whether the answer to a question about a file or a directory can have come at or after this moment. That something was
    /// put into a directory, or taken out, changes no answer that only says that the directory is there.
    pub fn came_since(&self, question: &Question, moment: Moment) -> bool {
        let is_older = |path: &String| {
            let there = fs::metadata(self.place(path)).ok().filter(Metadata::is_dir);
            there.is_some_and(|there| there.created().is_ok_and(|created| created < moment.time))
        };
        self.since(question, moment, false) != Since::Same
            && !matches!(question, Question::File(path) | Question::Link(path) | Question::May(path, _) if is_older(path))
    }

    /// How a right is since a moment, where `then` is the answer of the look at it, and the times of what it is about moved
    /// since: somebody wrote to the file, say. The kernel answers a right from the mode, owner and access list of the file, and
    /// of the directories on the way, and not from its times. So the right is looked at once more, and only another answer
    /// counts, or a time that shows that the mode, owner or access list changed since the moment ([`World::look`]).
    pub fn right_since(&self, question: &Question, then: &Answer, moment: Moment) -> Since {
        match self.anew_since(Some(SystemTime::now()), || self.answer_now(question)) {
            // Not by a look from before this answer, as in `after_read`.
            Some(now) if now == *then => {
                self.anew_since(Some(SystemTime::now()), || self.since_by_looks(question, moment, true))
            }
            _ => Since::Changed,
        }
    }

    /// Notes that the times of this directory say which entries it has, where that has to be so still later.
    fn lists(&self, at: &Path) {
        if let Some(all) = &mut *self.all.borrow_mut() {
            all.listed.insert(at.to_owned());
        }
    }

    /// Looks at what the question asks about, which was read at `path`. That leads to `at`.
    fn look(&self, question: &Question, path: &Path, at: &Path, walk: &mut Walk) {
        let Ok(there) = self.there(at, false) else { return walk.see(Since::CannotTell) };
        if is_of_entries(question) {
            self.lists(at);
        }
        if is_made_up(at) {
            if !walk.is_known {
                walk.see(Since::CannotTell);
            }
        } else if matches!(question, Question::Tree(_)) {
            walk.all(at, &|part| path.join(part.strip_prefix(at).unwrap_or(part)));
        } else if walk.is_another(&there, || path.to_owned()) {
            match question {
                Question::DirWithout(..) | Question::OthersIn(..) => walk.see(Since::CannotTell),
                Question::File(_) | Question::Program(_) | Question::OnPath(_) if there.is_dir() => {}
                // A write, or a name that comes or goes in a directory, moves the time of the content too, and another mode,
                // owner or access list only the other time. So where the right is known to be the same now, a change of the
                // content since is no change of it ([`World::right_since`]). Named limit: with a write after it, a right that
                // was gone for a while and is back is not seen.
                Question::May(..) if walk.is_known && is_of_content(at, &there) => {}
                Question::May(..) if there.is_dir() => walk.see(Since::CannotTell),
                _ => walk.see(Since::Changed),
            }
        }
    }

    /// Whether this content of a tree is still there but for what a unit changed itself, and nothing else in there changed since the
    /// moment. Something that was in the tree and that the unit changed or removed is missing then, so the rest is not this content.
    ///
    /// An entry that the unit makes or removes gives its directory a new time. So nobody sees there that somebody else had an entry in
    /// the same directory for a while, and a unit that read the names of that directory can have met it. Nor does anybody see that
    /// another directory was in the place of this one for a while where the unit made an entry in the one above it too. What gave it a
    /// new time after the unit had ended was somebody else.
    pub(crate) fn is_but_for_own(&self, question: &Question, content: &str, moment: Moment, unit: &Own) -> bool {
        let (Question::Tree(path), Some(lists)) = (question, &unit.lists) else { return false };
        let Some(end) = unit.ended.and_then(|ended| moment.as_of(ended)) else { return false };
        if unit.changed.is_empty() || moment.is_lost() || !self.foreseen.borrow().is_empty() {
            return false;
        }
        let place = self.place(path);
        let (Ok(tree), Ok(root)) = (place.canonicalize(), self.root().canonicalize()) else { return false };
        let own: BTreeMap<PathBuf, bool> =
            unit.changed.iter().map(|one| (root.join(one), Own::has_below(one))).collect();
        // Where it may have changed all of it, nothing says what others did there.
        if is_made_up(&tree) || tree.ancestors().any(|above| own.get(above) == Some(&true)) {
            return false;
        }
        let whose = |at: &Path| match own.get(at) {
            Some(true) => Whose::Own,
            Some(false) => Whose::Made,
            None => Whose::Others,
        };
        let above: BTreeSet<&Path> = own.keys().filter_map(|at| at.parent()).collect();
        let is_made = |at: &Path| matches!(whose(at), Whose::Made);
        let has_new_time = |at: &Path| above.contains(at) || is_made(at);
        let is_unseen = |at: &&Path| !is_made(at) && at.parent().is_some_and(|at| above.contains(at));
        if lists.iter().any(|one| has_new_time(&root.join(one))) || above.iter().any(is_unseen) {
            return false;
        }
        let mut walk = Walk { world: self, moment, is_known: true, links: LINKS, is: Since::Same, puts: false };
        if let Some(above) = Path::new(path).parent() {
            walk.follow(self.root().to_owned(), above, true);
        }
        walk.all_but(&tree, &whose, &|dir| above.contains(dir), end);
        let looked = SystemTime::now();
        walk.is == Since::Same
            && content_but_for(&tree, &whose, &mut |object, there| self.member(object, there, looked, false))
                .is_ok_and(|found| found.as_deref() == Some(content))
    }

    /// The root.
    pub fn root(&self) -> &Path {
        self.places.root()
    }

    /// The question to which the content of an output is the answer, where the output is now.
    pub fn question(&self, output: &Below, content: &str) -> Question {
        let at = self.places.at(output).unwrap_or_default();
        question_of(&at.strip_prefix(self.root()).unwrap_or(&at).to_string_lossy(), content)
    }

    /// Whether this content is where the output has to be. Fails where what is there can't be read for another reason than
    /// that it is not there, naming the part that can't be read: nobody can tell what would be put over it.
    ///
    /// A unit has many outputs and each is asked about more than once, so where a file is as it was when its digest was taken,
    /// this says so from the stamp alone: the question itself, and its answer, are not put together then. Both ways give the
    /// same, as both rest on that look at the file. An output that is a link is compared by where it leads, and not by the file
    /// that is there. What is foreseen to be put back is not on the disk, so the stamp says
    /// nothing of it.
    pub fn has(&self, output: &Below, content: &str) -> std::result::Result<bool, Unread> {
        if !matches!(kind_of(content).0, Kind::Tree | Kind::Link)
            && self.foreseen.borrow().is_empty()
            && let Some(at) = self.places.at(output)
            && let Ok((there, _)) = self.looked(&at, true)
            && there.is_file()
            && let stamp = Stamp::of(&there)
            && let Some(seen) = self
                .still_known(&at, &stamp, there.nlink(), |known| known.content.as_deref().map(|seen| seen == content))
            && let Some(is) = seen
        {
            self.see_first(&at, &stamp, there.nlink(), None);
            return Ok(is);
        }
        match self.answer(&self.question(output, content)) {
            Some(Answer::Found(found)) if found == content => return Ok(true),
            Some(Answer::Found(found)) if found != REFUSED => return Ok(false),
            Some(Answer::Absent) => return Ok(false),
            _ => {}
        }
        // The answer keeps no error: it is read again, to name the part and say why.
        let at = self.places.at(output).unwrap_or_default();
        let found = match kind_of(content).0 {
            Kind::Link => link(&at).map_err(unread(&at)),
            _ => content_where(&at, &mut |object, _| object.read().map(|read| read.content)),
        };
        match found {
            Ok(found) => Ok(found == content),
            Err(unread) if is_gone(&unread.error) => Ok(false),
            Err(unread) => Err(unread),
        }
    }

    /// What is at this path now, for whoever moves it away later and has to know then whether it is still that: the thing itself,
    /// and of a link not what it leads to. No file is read of which this process, or one before it, read the content under the
    /// stamp that it has. [`Expect::look`] is there where each file has such a stamp: a file that changed right before this look
    /// has none, as a write right after the look could leave it the same one. Where nothing is there, or it can't be read,
    /// nothing is expected.
    pub fn stands(&self, at: &Path) -> Expect {
        // The look comes before the content: what changes between the two is under another stamp then.
        let Ok(Some(look)) = away::Look::at(at) else { return Expect::default() };
        let content = match &look.target {
            Some(to) => Some(link_content(to.as_os_str().as_bytes())),
            None => {
                let looked = SystemTime::now();
                let content = |object: Object, there: &Metadata| {
                    let is_elsewhere = Some(there.dev()) != self.device();
                    let is_made_up = is_elsewhere && at.canonicalize().is_ok_and(|real| is_made_up(&real));
                    self.member(object, there, looked, is_made_up)
                };
                content_where(at, &mut { content }).ok()
            }
        };
        let is_known = content.is_some() && all_known(&self.seen.borrow().files, at, &look);
        Expect { look: is_known.then_some(look), content }
    }

    /// Whether a symbolic link is where this output has to be that is no checkout of the host ([`World::leads_into_checkout`]).
    pub fn is_link_of_no_checkout(&self, output: &Below) -> bool {
        let at = self.places.at(output).unwrap_or_default();
        let question = Question::Link(at.strip_prefix(self.root()).unwrap_or(&at).to_string_lossy().into_owned());
        let is_link = matches!(self.answer(&question), Some(Answer::Found(found)) if link_target(&found).is_some());
        is_link && !self.leads_into_checkout(&at)
    }

    /// Whether a symbolic link is at this path that leads into a directory of [`World::checking_out`], as its text says or
    /// where it ends: the host's copy of a content, which is kept as that content.
    pub fn leads_into_checkout(&self, at: &Path) -> bool {
        if self.checkouts.is_empty() || !fs::symlink_metadata(at).is_ok_and(|there| there.is_symlink()) {
            return false;
        }
        let Ok(to) = fs::read_link(at) else { return false };
        let leads: PathBuf = at.parent().unwrap_or(at).join(to).components().collect();
        let real = fs::canonicalize(at).ok();
        let is_in = |dir: &PathBuf| leads.starts_with(dir) || real.as_ref().is_some_and(|real| real.starts_with(dir));
        self.checkouts.iter().any(is_in)
    }

    fn file(&self, path: &Path) -> io::Result<String> {
        let (there, looked) = self.looked(path, true)?;
        if !there.is_file() {
            self.read_by_look.set(Some(looked));
            return Ok(kind(there.file_type()).to_owned());
        }
        let read = || {
            let (mut is_held, mut opened) = (false, None);
            let content = content(path, &mut |object| {
                let read = object.read()?;
                (is_held, opened) = (read.is_held, read.opened);
                Ok(read.content)
            })?;
            Ok(OneRead { content, is_held, opened })
        };
        // What the kernel makes up lies on file systems of its own. So a file on that of the root is none of it, wherever its
        // path leads.
        let is_made_up = || Some(there.dev()) != self.device() && can_be_made_up(path);
        self.known(path, &there, looked, read, is_made_up)
    }

    /// What `take` takes of what was found out about the file at this path, where that still holds for a file with this stamp
    /// and so many links: the stamp is the same, or the store moved its time of a change itself ([`World::is_ours`]). What
    /// was found out is then kept with this stamp and the most links from now on, and what the user may do with it is not:
    /// another access list moves that time too. Any other move of that time is an edit for all that anybody can tell, also
    /// a name made elsewhere: who gives the file the right to write, edits it, sets its times back and takes the right away
    /// moves no more. So the file is read again.
    fn still_known<T>(&self, path: &Path, stamp: &Stamp, links: u64, take: impl FnOnce(&Known) -> T) -> Option<T> {
        {
            let seen = self.seen.borrow();
            let known = seen.files.get(path)?;
            if known.stamp == *stamp && known.links >= links {
                return Some(take(known));
            }
            if known.stamp != *stamp && !self.is_ours(&known.stamp, stamp) {
                return None;
            }
        }
        let mut seen = self.seen.borrow_mut();
        let known = seen.files.get_mut(path)?;
        if known.stamp != *stamp {
            (known.stamp, known.may) = (*stamp, 0);
        }
        known.links = known.links.max(links);
        self.learned.set(true);
        Some(take(known))
    }

    /// The content of the file at this path, which a look at the time `looked` found `there`: what was seen of it where its
    /// stamp is the same, else what `read` gives, which is kept for later looks where it is of that same stamp. `read` says too
    /// whether somebody had the file open for writing. Then it is kept for this run alone, so each run reads the file until one
    /// finds that nobody has it open: who has it mapped can change it, and the stamp stays, also after it is closed.
    ///
    /// Where the content is that of the stamp which the look found, the look says what the file held, and counts as the read of it
    /// ([`World::read_by_look`]): it came from memory by that stamp, or the stamp was the same after it was read.
    fn known(
        &self,
        path: &Path,
        there: &Metadata,
        looked: SystemTime,
        read: impl FnOnce() -> io::Result<OneRead>,
        is_made_up: impl FnOnce() -> bool,
    ) -> io::Result<String> {
        let stamp = Stamp::of(there);
        self.see_first(path, &stamp, there.nlink(), None);
        let mut may = 0;
        if let Some((seen, known_may)) =
            self.still_known(path, &stamp, there.nlink(), |known| (known.content.clone(), known.may))
        {
            if let Some(content) = seen {
                self.read_by_look.set(Some(looked));
                return Ok(content);
            }
            may = known_may;
        }
        // Only where no unit ended since it was read: one can have run while another program wrote through a map, which
        // leaves the stamp, also for a unit that is decided after it.
        let is_good = |held: &&Held| held.stamp == stamp && self.shares.get() && held.moves == self.moves.get();
        if let Some(content) = self.held.borrow().get(path).filter(is_good).and_then(|held| held.content.clone()) {
            return Ok(content);
        }
        let moves = self.moves.get();
        let holds = holds(path, there, looked);
        let began = millis(SystemTime::now());
        let (found, tells) = stamp.read_for(path, read);
        let OneRead { content, is_held, opened } = found?;
        let is_that = opened.is_none_or(|opened| opened == stamp);
        let is_steady = is_that && stamp == Stamp::of(&fs::metadata(path)?) && tells;
        if is_held {
            let held = Held { stamp, moves, content: is_steady.then(|| content.clone()) };
            self.held.borrow_mut().insert(path.to_owned(), held);
            return Ok(content);
        }
        self.held.borrow_mut().remove(path);
        if holds == Holds::No || !is_steady || is_made_up() {
            return Ok(content);
        }
        if holds == Holds::Yes {
            self.read_by_look.set(Some(looked));
        }
        let mut seen = self.seen.borrow_mut();
        let is_the_same_again = |once: &ReadOnce| {
            once.stamp == stamp
                && once.content == content
                && began.checked_sub(once.at).is_some_and(|it| it >= AGAIN_MS)
        };
        if holds == Holds::Yes || holds == Holds::Again && seen.once.get(path).is_some_and(is_the_same_again) {
            self.see_first(path, &stamp, there.nlink(), Some(content.strip_suffix(" x").unwrap_or(&content)));
            let known = Known { may, links: there.nlink(), ..Known::content(stamp, content.clone()) };
            seen.once.remove(path);
            seen.files.insert(path.to_owned(), known);
            self.learned.set(true);
        } else {
            let once = ReadOnce { stamp, content: content.clone(), at: millis(SystemTime::now()) };
            if seen.take_once(path.to_owned(), once) {
                self.learned.set(true);
            }
        }
        Ok(content)
    }

    /// Whether this user may do this with what is at a path. Only the kernel says it, and [`World::is_remembered`] says how
    /// long a "yes" of it holds.
    fn right(&self, path: &Path, what: &str) -> Answer {
        self.right_by(path, what, || may(path, what))
    }

    /// The same, where `may` asks the kernel.
    fn right_by(&self, path: &Path, what: &str, may: impl FnOnce() -> Answer) -> Answer {
        if self.is_remembered(path, what) {
            return Answer::Found("yes".to_owned());
        }
        let (true, Some(bit), Ok((there, _))) =
            (self.rights_hold() && !is_made_up(path), right_bit(what), self.looked(path, true))
        else {
            return may();
        };
        let stamp = Stamp::of(&there);
        let (answer, tells) = stamp.read_for(path, may);
        let is_same = || fs::metadata(path).is_ok_and(|there| Stamp::of(&there) == stamp);
        if matches!(&answer, Answer::Found(text) if text == "yes") && tells && is_same() {
            let is_ours = |known: &Known| self.is_ours(&known.stamp, &stamp);
            let mut seen = self.seen.borrow_mut();
            let fresh = Known { stamp, content: None, may: 0, links: there.nlink() };
            let known = seen.files.entry(path.to_owned()).or_insert_with(|| fresh.clone());
            if known.stamp != stamp && is_ours(known) {
                // What was read holds, and no right: another access list moves the time of a change too.
                (known.stamp, known.may, known.links) = (stamp, 0, known.links.max(there.nlink()));
            } else if known.stamp != stamp {
                *known = fresh;
            }
            known.may |= bit;
            self.learned.set(true);
        }
        answer
    }

    /// Whether the kernel said "yes" to this question, and that still holds: the stamp of what is there is the same, and so
    /// are the user and the mounts. Another mode, owner or access list moves the time of a change, and where a directory on
    /// the way lets this user through no more, the look finds no stamp.
    ///
    /// Named limit: a link on the way that leads to the same file by another mount from now on, one that may only be read.
    fn is_remembered(&self, path: &Path, what: &str) -> bool {
        let (true, Some(bit), Ok((there, _))) = (self.rights_hold(), right_bit(what), self.looked(path, true)) else {
            return false;
        };
        let is_known = |known: &Known| known.may & bit != 0 && known.stamp == Stamp::of(&there);
        self.seen.borrow().files.get(path).is_some_and(is_known)
    }

    /// Whether what is known of rights is of this user and these mounts, once what is not is forgotten. It is looked up once
    /// for all looks that are kept, also where the engine puts outputs meanwhile, and while a unit may write nothing is known.
    fn rights_hold(&self) -> bool {
        let Some(number) = self.looks.borrow().as_ref().map(|looks| looks.first) else { return false };
        if self.rights_of.replace(Some(number)) != Some(number) {
            let whose = whose_rights().unwrap_or_default();
            let mut seen = self.seen.borrow_mut();
            if seen.whose != whose {
                seen.files.values_mut().for_each(|known| known.may = 0);
                seen.whose = whose;
            }
        }
        !self.seen.borrow().whose.is_empty()
    }

    /// The file system of the root, where the root is no directory that the kernel makes up. It is the same for as long as
    /// the root is there: another one that is put over it has another number.
    fn device(&self) -> Option<u64> {
        *self.device.get_or_init(|| {
            let root = self.root().canonicalize().ok().filter(|root| !is_made_up(root))?;
            fs::metadata(root).ok().map(|there| there.dev())
        })
    }

    /// Takes that the store made or removed a name of a file itself, or set its mode as it was, which moved its time of a
    /// change from the stamp `before` to `after` and nothing else ([`is_named_between`]). What was found out about the file
    /// with `before` holds with `after` from now on, also in what is stored for later runs: they do not read it again.
    ///
    /// A run makes many names and knows many files. So nothing is searched for here: who compares what is known of a file
    /// follows the moves ([`World::latest`]), and who takes all of it gets it as it is after them ([`World::settle_names`]).
    pub fn named(&self, before: &Stamp, after: &Stamp) {
        if before == after {
            return;
        }
        self.own.borrow_mut().entry(after.file).or_default().push((*before, *after));
        self.has_moved.set(true);
    }

    /// The stamp that a file with this one has after all that the store itself moved since ([`World::named`]).
    fn latest(&self, then: Stamp) -> Stamp {
        let own = self.own.borrow();
        let names = own.get(&then.file).into_iter().flatten();
        names.fold(then, |at, (before, after)| if *before == at { *after } else { at })
    }

    /// Brings all that is known to those moves, in one way through it.
    fn settle_names(&self) {
        if !self.has_moved.replace(false) {
            return;
        }
        for known in self.seen.borrow_mut().files.values_mut() {
            let now = self.latest(known.stamp);
            if now != known.stamp {
                known.stamp = now;
                self.learned.set(true);
            }
        }
    }

    /// Whether a file that had the stamp `then` has `now` only because the store made or removed names of it itself since
    /// ([`World::named`]): no other change can have come in between.
    pub fn is_ours(&self, then: &Stamp, now: &Stamp) -> bool {
        self.own.borrow().contains_key(&now.file) && self.latest(*then) == *now
    }

    /// Notes the content of a file that the store has just put at this path, with the stamp that its own write left there
    /// ([`crate::store::Store::stamps_put`]). The digest is that of the bytes that it wrote, so nobody has to read them again to
    /// know it, neither in this run nor in the next one.
    ///
    /// Only where a write of somebody else can not leave this stamp. In the tick of the clock in which the file came to its place it
    /// would leave the time of the last change as it is, and so the time of the content has to be from before that tick
    /// ([`crate::clock::right_before`]): each write moves that one.
    pub fn knows_put(&self, path: &Path, stamp: Stamp, content: &str) {
        let is_file = matches!(kind_of(content).0, Kind::File | Kind::Program);
        if is_file && crate::clock::is_right_before(stamp.modified, stamp.changed) {
            self.seen.borrow_mut().files.insert(path.to_owned(), Known::content(stamp, content.to_owned()));
            self.learned.set(true);
        }
    }

    /// Notes this look at a file in [`World::first`].
    pub(crate) fn see_first(&self, path: &Path, stamp: &Stamp, links: u64, content: Option<&str>) {
        if stamp.mode & 0o222 != 0 {
            return;
        }
        let mut first = self.first.borrow_mut();
        let content = content.map(str::to_owned);
        let one = first.entry(path.to_owned()).or_insert(First { stamp: *stamp, links, content: None, checked: None });
        one.links = links.max(one.links);
        // What was first seen holds where only the time of a change moved, and the bytes are those of then where they are
        // known both times. Else it is no ground for later.
        let is_other = content.is_some() && one.content.is_some() && content != one.content;
        if !one.stamp.may_hold(stamp, one.links) || is_other {
            *one = First { stamp: *stamp, links, content, checked: None };
        } else if one.content.is_none() && one.stamp == *stamp {
            one.content = content;
        }
    }

    /// Whether this process saw this file at this path, `at`, before the moment, and it still holds what it held then: only the
    /// time of a change moved since ([`Stamp::may_hold`]), which a name of it that was made or removed elsewhere moves. It is not
    /// enough that the process saw the file: a cache has the object of another version too, and whoever puts that one at the
    /// path moves no more than the time that a link to it moves. Who gives the file the right to write, edits it, sets its times
    /// back and takes the right away moves no more than that either, and after the moment the run can have read either. So the
    /// file is read once more, and holds only with the bytes that it had when it was first seen there: where those are not
    /// known, it does not hold. Named limit: another object that is put at the path and away again, with the first one back,
    /// all of it while a unit runs, is not seen.
    fn held_since(&self, at: &Path, there: &Metadata, moment: SystemTime) -> bool {
        let now = Stamp::of(there);
        let content = {
            let first = self.first.borrow();
            let Some(one) = first.get(at) else { return false };
            if one.stamp.since(moment) || !one.stamp.may_hold(&now, there.nlink().max(one.links)) {
                return false;
            }
            if one.stamp == now || one.checked == Some(now) {
                return true;
            }
            let Some(content) = one.content.clone() else { return false };
            content
        };
        let (read, tells) = now.read_for(at, || Object::File(at).digest());
        let is_same =
            read.is_ok_and(|read| read == content) && fs::metadata(at).is_ok_and(|after| Stamp::of(&after) == now);
        if is_same
            && tells
            && let Some(one) = self.first.borrow_mut().get_mut(at)
        {
            one.checked = Some(now);
        }
        is_same
    }

    /// The stamp of the file of this question, and the most links that it was seen with since it had this content, where what was
    /// found out about it says that it has this content: from the last read of it that holds for its stamp ([`World::known`]).
    pub fn known_stamp(&self, question: &Question, content: &str) -> Option<(Stamp, u64)> {
        let Question::File(path) = question else { return None };
        let seen = self.seen.borrow();
        let known = seen.files.get(&self.place(path))?;
        (known.content.as_deref() == Some(content)).then(|| (self.latest(known.stamp), known.links))
    }

    /// [`World::since`] for the answer that a unit's record has for this question, where `was` is what a look before the run
    /// found of the file of the question with that answer ([`World::known_stamp`]). Where that is from before the moment, a
    /// later move of the time of a change alone is no change of the file where it has that answer still
    /// ([`World::holds_but_for_its_time`]).
    pub fn since_holding(&self, question: &Question, moment: Moment, is_known: bool, was: Option<Was<&str>>) -> Since {
        let (Some(was), Question::File(path)) = (was, question) else {
            return self.since(question, moment, is_known);
        };
        let was = Was { stamp: was.stamp, links: was.links, content: was.content.to_owned(), said: was.said };
        *self.holding.borrow_mut() = Some((self.place(path), was));
        let since = self.since(question, moment, is_known);
        *self.holding.borrow_mut() = None;
        since
    }

    /// Whether the file at `at` is that of [`World::since_holding`], and holds the answer that the record has: the look before
    /// the moment found it with that answer, and since then only its time of a change moved. Its device, inode, size, type,
    /// rights and time of a content change stay. Where the run said that it got that answer, and no other one ([`Was::said`]),
    /// the file has at least as many names as the look saw; where it did not, it has more: one more name of it, made
    /// elsewhere, moves no more, as a host does that links an output with the same bytes in its place. A host that removes
    /// the old output first, and does not say what the run got, leaves as many names as before, and so its unit starts: of
    /// such a file, another file put at the path for a while, or other bytes written into it in place and then the first
    /// ones again with its times and rights put back, all while the unit runs, leave the same names, and the times of the
    /// file tell nothing of them. A name less is never held so: a cache removes names of what nobody may write
    /// ([`World::held_since`]). Who writes other bytes into the file in place and puts its times back moves no more either,
    /// so it is read once more, and the stamp before that read and the one after it are the same and those of the look.
    /// Named limits: where the run says that it got that answer, it is what the run read; and where a name more is all that
    /// tells, of such a file other bytes written into it in place and then the first ones again, its times put back each
    /// time, and a name made of it beside that, all while the unit runs, are not seen. Where the read is kept for that stamp
    /// ([`crate::clock::read_for`]), what was found out about the file holds with it from now on, and the rights that are
    /// known of it do not: another access list moves that time too.
    fn holds_but_for_its_time(&self, at: &Path, there: &Metadata, moment: SystemTime) -> bool {
        let (was, answer, said, links) = match &*self.holding.borrow() {
            Some((path, was)) if path == at => (was.stamp, was.content.clone(), was.said, was.links),
            _ => return false,
        };
        let now = Stamp::of(there);
        let names = if said { there.nlink() >= links } else { there.nlink() > links };
        let is_other = Stamp { changed: now.changed, ..was } != now || links == 0 || !names;
        if was.since(moment) || is_other || !fs::metadata(at).is_ok_and(|before| Stamp::of(&before) == now) {
            return false;
        }
        let (read, tells) = now.read_for(at, || content(at, &mut |object| object.digest()));
        let is_same =
            read.is_ok_and(|read| read == answer) && fs::metadata(at).is_ok_and(|after| Stamp::of(&after) == now);
        if is_same && tells {
            let mut seen = self.seen.borrow_mut();
            if let Some(known) = seen.files.get_mut(at).filter(|known| self.latest(known.stamp) == was) {
                (known.stamp, known.may, known.links) = (now, 0, known.links.max(there.nlink()));
                self.learned.set(true);
            }
        }
        is_same
    }

    /// The digest of one object of a directory: a file's as for a question about that file alone, from what was seen of it
    /// where its stamp is the same, so that a look without a run keeps the digests of a directory's files too. `there` is
    /// what the look at the directory found of the file, at a time after `looked`; whether it is on a made-up file system
    /// the directory says. Whether the file is a program the directory's digest says itself.
    fn member(&self, object: Object, there: &Metadata, looked: SystemTime, is_made_up: bool) -> io::Result<String> {
        let Object::File(path) = object else { return object.digest() };
        let read = || {
            let read = Object::File(path).read()?;
            Ok(OneRead { content: read.content + if is_executable(there) { " x" } else { "" }, ..read })
        };
        let found = self.known(path, there, looked, read, || is_made_up)?;
        Ok(found.strip_suffix(" x").map(str::to_owned).unwrap_or(found))
    }

    /// A variable as the plug-in has it: `PWD` names the root by its real path ([`environment`]).
    fn variable(&self, name: &str) -> Answer {
        let is_given = self.given.as_ref().is_none_or(|given| name == "PATH" || given.iter().any(|one| one == name));
        let real = || self.root().canonicalize().unwrap_or_else(|_| self.root().to_owned()).into_os_string();
        match std::env::var_os(name).filter(|_| is_given) {
            None => Answer::Absent,
            Some(value) => {
                let value = if name == "PWD" { real() } else { value };
                value.into_string().map_or(Answer::Unknown, Answer::Found)
            }
        }
    }

    /// The places whose location the values of these questions hold: the value of a variable, and the arguments with which
    /// the plug-in started. Whoever has such a value can make a whole path of its own, so a result of such a unit holds in
    /// that checkout alone. The paths of the questions themselves are [`Places::named_by`].
    pub fn in_values<'q>(&self, questions: impl IntoIterator<Item = &'q Question>) -> BTreeSet<String> {
        let mut search = self.places.search();
        for question in questions {
            match question {
                Question::Variable(name) => {
                    if let Answer::Found(text) = self.variable(name) {
                        search.whole(text.as_bytes());
                    }
                }
                Question::Arguments(()) => {
                    let words: Vec<&[u8]> = self.command.iter().map(|word| word.as_encoded_bytes()).collect();
                    search.whole(&words.join(&b' '));
                }
                _ => {}
            }
        }
        search.found()
    }

    fn on_path(&self, name: &str) -> io::Result<PathBuf> {
        let path = std::env::var_os("PATH").unwrap_or_default();
        for at in std::env::split_paths(&path).map(|dir| self.root().join(dir).join(name)) {
            match self.there(&at, true) {
                Ok(there) if there.is_file() && runs(&there) => return Ok(at),
                Err(error) if !is_answer(&error) => return Err(error), // it can be here
                _ => {}
            }
        }
        Err(ErrorKind::NotFound.into())
    }
}

/// The bytes of a path, which is what a map of looks is keyed by.
fn bytes(path: &Path) -> &[u8] {
    path.as_os_str().as_bytes()
}

/// Whether [`Path::components`] gives this path as it is written.
pub(crate) fn is_as_parts(path: &[u8]) -> bool {
    !path.ends_with(b"/")
        && !path.ends_with(b"/.")
        && memmem::find(path, b"//").is_none()
        && memmem::find(path, b"/./").is_none()
}

/// The path as [`Path::components`] gives it.
fn as_parts(path: PathBuf) -> PathBuf {
    if is_as_parts(bytes(&path)) { path } else { path.components().collect() }
}

/// A number for a path, to count which were looked at.
fn number_of(path: &Path, follow: bool) -> u64 {
    BuildHasherDefault::<Mix>::default().hash_one((bytes(path), follow))
}

/// The digest of these bytes, as the engine writes it.
pub fn digest(bytes: &[u8]) -> String {
    hex(Sha256::new_with_prefix(bytes))
}

pub(crate) fn hex(hash: Sha256) -> String {
    hash.finalize().iter().fold(String::with_capacity(64), |mut text, byte| {
        let _ = write!(text, "{byte:02x}");
        text
    })
}

/// The files that this process never opens, in all its threads: the path of each, with its last part and that of the path
/// that it leads to.
static NEVER_OPENED: RwLock<Vec<(PathBuf, Vec<OsString>)>> = RwLock::new(Vec::new());

/// Names a file that this process must not open from now on, so that a question about it has no answer. A host keeps a
/// database open in the same process, and marks that by a lock of `fcntl(2)`. The process loses it as soon as it closes any
/// handle of that file, also one that was opened only to read. The next process that opens the database then takes itself for
/// the only one, and damages it.
///
/// One that is not there yet is a file that the host will make at this path.
pub fn never_open(path: PathBuf) {
    let leads_to = path.canonicalize().ok();
    let names = [Some(&path), leads_to.as_ref()].into_iter().flatten().filter_map(|path| path.file_name());
    let names = names.map(OsStr::to_owned).collect();
    let mut held = NEVER_OPENED.write().unwrap_or_else(PoisonError::into_inner);
    held.retain(|(one, _)| *one != path);
    held.push((path, names));
}

/// By what the file is and not by its name, since a link can lead there.
///
/// A file with one hard link has one name, and a path to it that does not end with a symbolic link ends with that name. So
/// what has one hard link and none of the names of the files that are never opened is none of them, wherever these are now.
/// This takes nothing from an earlier look: it only needs no look at those files. A file system can take two names for one
/// where only the case of a letter differs, so that does not make another name, and of letters beyond ASCII nobody can tell.
/// One file alone can be mounted at a second place, with one hard link and another name. That is not seen here, and the lock
/// is kept there by [`apart`] alone, which reads each file so that the host loses none.
fn is_never_opened(path: &Path) -> bool {
    let held = NEVER_OPENED.read().unwrap_or_else(PoisonError::into_inner);
    if held.is_empty() {
        return false;
    }
    let is_another = |name: &OsStr| {
        let mut names = held.iter().flat_map(|(_, names)| names);
        name.is_ascii() && names.all(|one| one.is_ascii() && !one.eq_ignore_ascii_case(name))
    };
    if path.file_name().is_some_and(is_another)
        && fs::symlink_metadata(path).is_ok_and(|there| !there.is_symlink() && there.nlink() == 1)
    {
        return false;
    }
    let file = |path: &Path| fs::metadata(path).ok().map(|there| (there.dev(), there.ino()));
    file(path).is_some_and(|this| held.iter().any(|(one, _)| file(one) == Some(this)))
}

/// What is said of a file that somebody had open for writing.
pub const WRITTEN_TO: &str = "was open for writing when it was read, so what it holds later can be another thing";

/// Whether the files whose content is read are noted in [`READ`].
static IS_COUNTED: AtomicBool = AtomicBool::new(false);
static READ: Mutex<Vec<PathBuf>> = Mutex::new(Vec::new());

/// The files whose content this process read since the last call, one entry for each time. The first call gives none, and
/// from then on they are noted. A test of a host asks this, since nothing else in the host's process sees such a read.
pub fn files_read() -> Vec<PathBuf> {
    IS_COUNTED.store(true, Ordering::Relaxed);
    std::mem::take(&mut READ.lock().unwrap_or_else(PoisonError::into_inner))
}

/// Where nobody can tell whether a file is written to, and why, as it was found first.
static CANNOT_TELL: OnceLock<String> = OnceLock::new();

fn cannot_tell(path: &Path, error: i32) {
    CANNOT_TELL.get_or_init(|| format!("{}: {}", path.display(), io::Error::from_raw_os_error(error)));
}

/// How long to wait between looks, in milliseconds, where a program that is just being started may still have what the process
/// that starts it has open.
const PAUSES: [u64; 8] = [1, 2, 4, 8, 16, 32, 64, 128];

/// The files that somebody still had open for writing after all pauses, so that each costs them once: by device and inode, and
/// by when it was made, since a new file can get the inode of one that is gone.
static HELD: Mutex<BTreeSet<(u64, u64, Option<SystemTime>)>> = Mutex::new(BTreeSet::new());
/// So many files get all pauses. A server can really have many files open, and the others get only the short ones then.
const HELD_AT_LENGTH: usize = 4;

/// Whether somebody has this open file at this path open for writing too, now ([`open`]).
fn is_written_to(path: &Path, file: &File) -> bool {
    is_open_for_writing(file).unwrap_or_else(|error| {
        if error != libc::EACCES {
            cannot_tell(path, error);
        }
        false
    })
}

/// Opens a file to read it, and says whether somebody has it open for writing: what is read of it can be another thing than
/// what it holds later, and its time does not show that. A read of a file of somebody else, about which the kernel answers
/// nobody else, is as one of a file that nobody writes to. So is one on a file system that can't tell, which is said once.
///
/// A program that another thread starts has all that this process has open until it runs its own code, also a file that was
/// just written and closed here. That lasts some milliseconds, on a busy machine up to about 150, and writes nothing. So a
/// writer is looked for again before it counts. Nothing is read before the last look, so what is read is all that was there
/// then.
fn open(path: &Path) -> io::Result<(File, bool)> {
    let file = File::open(path)?;
    let is_written_to = || is_written_to(path, &file);
    if !is_written_to() {
        return Ok((file, false));
    }
    let of = file.metadata().map(|of| (of.dev(), of.ino(), of.created().ok()))?;
    let held = || HELD.lock().unwrap_or_else(PoisonError::into_inner);
    let known = held();
    let pauses: &[u64] = match known.len() {
        _ if known.contains(&of) => &[],
        HELD_AT_LENGTH.. => &PAUSES[..4],
        _ => &PAUSES,
    };
    drop(known);
    for pause in pauses {
        std::thread::sleep(Duration::from_millis(*pause));
        if !is_written_to() {
            return Ok((file, false));
        }
    }
    held().insert(of);
    Ok((file, true))
}

/// Whether somebody can be in the middle of the `write` that gave a file its time, so that it holds other bytes later under
/// the same stamp. `looked` is from before the look that found it `there`. Whoever keeps what it reads for the stamp asks
/// this before it reads. Where nobody can tell who has the file open, one that has just changed counts as written to.
pub fn may_be_in_a_write(path: &Path, there: &Metadata, looked: SystemTime) -> bool {
    let is_held = || File::open(path).map(|file| is_open_for_writing(&file).unwrap_or(true));
    crate::clock::can_go_on((there.ctime(), there.ctime_nsec()), there.size(), looked)
        && (is_never_opened(path) || apart(path, is_held).unwrap_or(true))
}

/// The digest of the file at a path, and whether somebody has it open for writing ([`Object::read`]). Then nothing may be kept for
/// its stamp: who has it mapped can change it later, and the stamp stays.
pub fn digest_and_held(path: &Path) -> io::Result<(String, bool)> {
    Object::File(path).read().map(|read| (read.content, read.is_held))
}

/// Whether what is read of a file from now on holds for as long as its stamp stays.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Holds {
    Yes,
    /// Somebody can be in the middle of a write to it.
    No,
    /// Nobody can tell. It does once a second read gives the same ([`AGAIN_MS`]).
    Again,
    /// The same, and the write that gave the file its time can still go on, so this read can only be the first of the two.
    AsFirst,
}

/// Whether what is read of a file from now on holds for as long as its stamp stays. `looked` is from before the look that found it
/// `there`.
///
/// Where the kernel does not say who has the file open because it is somebody else's, only a file that has just changed counts as
/// written to. What the answer "nobody" is worth is another thing on each file system ([`nobody_stands_after`]).
fn holds(path: &Path, there: &Metadata, looked: SystemTime) -> Holds {
    let changed = (there.ctime(), there.ctime_nsec());
    let is = |holds| if holds { Holds::Yes } else { Holds::No };
    let goes_on = crate::clock::can_go_on(changed, there.size(), looked);
    let stands_after = nobody_stands_after(path);
    // Who reads the file asks once more who has it open.
    if stands_after == Some(0) && !goes_on || is_never_opened(path) {
        return is(!goes_on);
    }
    let untold = |error| {
        cannot_tell(path, error);
        if goes_on { Holds::AsFirst } else { Holds::Again }
    };
    match apart(path, || File::open(path).map(|file| is_open_for_writing(&file))) {
        Err(_) | Ok(Ok(true)) => Holds::No,
        Ok(Err(libc::EACCES)) => is(!goes_on),
        Ok(Err(error)) => untold(error),
        Ok(Ok(false)) => match stands_after {
            Some(0) => Holds::Yes,
            Some(age) => is(!crate::clock::is_since(changed, looked - Duration::from_millis(age.unsigned_abs()))),
            None => untold(libc::EOPNOTSUPP),
        },
    }
}

/// Runs `read`, which opens the file and closes it again, as [`apart`] does. Fails for a file that this process may not open
/// ([`never_open`]).
fn reading<T: Send>(path: &Path, read: impl FnOnce() -> io::Result<T> + Send) -> io::Result<T> {
    static SAID: Once = Once::new();
    let _span = Span::new(Class::Hash);
    if IS_COUNTED.load(Ordering::Relaxed) {
        READ.lock().unwrap_or_else(PoisonError::into_inner).push(path.to_owned());
    }
    if is_never_opened(path) {
        return Err(io::Error::new(ErrorKind::ResourceBusy, "is a file that the host has open and that is never read"));
    }
    let found = apart(path, read);
    // The thread that reads has no error output.
    if let Some(what) = CANNOT_TELL.get() {
        SAID.call_once(|| {
            crate::aside::tell(&format!("nobody can tell whether a file is written to while it is read: {what}"))
        });
    }
    found
}

/// The digest of a file of the store, which is also copied to `to`. The store can share the file with the project.
pub fn copy(from: &Path, to: Option<&Path>) -> io::Result<String> {
    reading(from, || copy_from(File::open(from)?, to, &mut |_| {}))
}

/// [`copy`] to `to`, for one who names the file that the system refused: the outer error is of the file of the store, which
/// was not opened, the inner one of what came after, as the writing of `to`.
pub fn copy_into(from: &Path, to: &Path) -> io::Result<io::Result<String>> {
    reading(from, || Ok(copy_from(File::open(from)?, Some(to), &mut |_| {})))
}

/// The digest of a file, which is also copied to `to`, and whether somebody has it open for writing. `see` sees each part of
/// its bytes.
pub fn take_in(path: &Path, to: &Path, see: &mut (dyn FnMut(&[u8]) + Send)) -> io::Result<(String, bool)> {
    take_in_stamped(path, to, false, see).map(|(digest, is_written_to, _)| (digest, is_written_to))
}

/// [`take_in`], and with `stamp` the stamp of the open file right before the read, where it still has that one right after the
/// read: a look at the open file before and one after. A look that fails gives none.
pub fn take_in_stamped(
    path: &Path,
    to: &Path,
    stamp: bool,
    see: &mut (dyn FnMut(&[u8]) + Send),
) -> io::Result<(String, bool, Option<Stamp>)> {
    reading(path, || {
        let (file, is_written_to) = open(path)?;
        let look = || if stamp { file.metadata().ok().map(|there| Stamp::of(&there)) } else { None };
        let before = look();
        let digest = copy_from(&file, Some(to), see)?;
        let held = before.filter(|before| look() == Some(*before));
        Ok((digest, is_written_to, held))
    })
}

/// What [`take_in_beside`] found of the host's file.
pub enum Beside {
    /// It can't be kept, and nothing was read.
    Not,
    /// It had other bytes, or it changed while it was read, or it could not be linked: the file is to be copied, and `see` saw
    /// each part of it once by then.
    Other,
    /// It had the same bytes. It is the object with this digest, or `scratch` is another name of it now.
    Same {
        /// The digest.
        digest: String,
        /// Whether somebody has the file of the output open for writing.
        is_written_to: bool,
        /// Whether `scratch` is another name of it, which goes in place of the object.
        at_scratch: bool,
        /// Its stamp right before the store's name, and the clock right before that name, where that stamp is the one that
        /// the read found, and its handle held a lease for reading from the open to the name: the store looks at the object,
        /// after its rename into the objects where `scratch` is the name, and takes its time of a change as its own move where
        /// only that moved, and within this clock and the next one ([`is_named_between`]).
        named: Option<(Stamp, SystemTime)>,
        /// Its stamp and links as the read found them, before the link moved its time of a change.
        read: (Stamp, u64),
    },
}

/// As [`take_in`], where the host says that the file at `beside` has the same bytes: in place of a copy, each part is compared
/// with that file, and where the output is that file itself, as a checkout by hard links leaves it, it is read once alone. It
/// counts only where it is no link, nobody may write it, it is this user's on the file system of `objects` (a file there has
/// `device`, which is not always the device of the directory), and where its open handle shows the same stamp before the
/// read and after: a write moves its times. Where it is the same,
/// and is not the object of that digest in `objects` already, `scratch` becomes another name of it. Where it is that object
/// already, its time of a change moves, as a new name's would: a collection takes the age of a file with several names from
/// it, and this run names the object in a record only later.
///
/// All of this is done with files that are open in the thread that reads ([`reading`]): another one has none of them. With
/// `stamp`, and where it is [`Beside::Same`], it also gives the stamp of the output's own file right before the read, where it
/// still had that one right after it, as [`take_in_stamped`] does.
pub fn take_in_beside(
    path: &Path,
    beside: &Path,
    objects: &Path,
    device: u64,
    scratch: &Path,
    stamp: bool,
    see: &mut (dyn FnMut(&[u8]) + Send),
) -> io::Result<(Beside, Option<Stamp>)> {
    thread_local! {
        static PARTS: Cell<(Vec<u8>, Vec<u8>)> = const { Cell::new((Vec::new(), Vec::new())) };
    }
    reading(path, move || {
        let Some((mut other, before, is_leased)) = open_beside(beside, device) else {
            return Ok((Beside::Not, None));
        };
        let (mut file, is_written_to) = open(path)?;
        let opened = file.metadata()?;
        if opened.size() != before.size {
            return Ok((Beside::Not, None));
        }
        // The output is the file beside itself, as a checkout by hard links leaves it: its bytes are those beside, and the one
        // read gives their digest. Its stamp after the read still has to be the one before it.
        let is_itself = (opened.dev(), opened.ino()) == before.file;
        if IS_COUNTED.load(Ordering::Relaxed) && !is_itself {
            READ.lock().unwrap_or_else(PoisonError::into_inner).push(beside.to_owned());
        }
        let (mut part, mut theirs) = PARTS.take();
        part.resize(1 << 17, 0);
        theirs.resize(1 << 17, 0);
        let mut hash = Sha256::new();
        let mut is_same = true;
        loop {
            let size = file.read(&mut part)?;
            if size == 0 {
                break;
            }
            profile::bytes(Class::Hash, size);
            hash.update(&part[..size]);
            see(&part[..size]);
            is_same = is_same
                && (is_itself || (other.read_exact(&mut theirs[..size]).is_ok() && theirs[..size] == part[..size]));
        }
        PARTS.set((part, theirs));
        let after = if stamp { file.metadata().ok().map(|after| Stamp::of(&after)) } else { None };
        let stamped = after.filter(|after| *after == Stamp::of(&opened));
        let read = other.metadata()?;
        let is_whole = is_itself || matches!(other.read(&mut [0]), Ok(0));
        if !(is_same && is_whole && Stamp::of(&read) == before) {
            return Ok((Beside::Other, None));
        }
        let digest = hex(hash);
        let is_it = |there: Metadata| (there.dev(), there.ino()) == before.file;
        let at_scratch = !fs::symlink_metadata(objects.join(&digest)).is_ok_and(is_it);
        // The look right before the name, the clock, the name: nothing comes between them. Where its mode is set as it is, as
        // for a file that is the object already, that moves its time of a change as a name does. The store reads the clock
        // after it, once the rename into the objects that moves it too is done.
        let last = other.metadata()?;
        let from = SystemTime::now();
        let is_named = if at_scratch { link_open(&other, scratch) } else { other.set_permissions(last.permissions()) };
        if is_named.is_err() {
            return Ok((Beside::Other, None));
        }
        // Who had it open for writing, or mapped so, can have changed it with no time that moves: it is kept then, but not as
        // checked, and its first use reads it.
        let named = (is_leased && Stamp::of(&last) == before && is_still_leased(&other)).then_some((before, from));
        Ok((Beside::Same { digest, is_written_to, at_scratch, named, read: (before, read.nlink()) }, stamped))
    })
}

/// Whether a file whose stamp was `before` right before this process made or removed a name of it between `from` and `to`, or
/// set its mode as it was, now has `after` only for that: nothing but its time of a change moved, and that time lies between
/// the two, or within a [`crate::clock::TICK`] before, as a file system's clock can be behind. A write after `to` gives it a
/// later time, and the store reads it again before it trusts it. A write between the look that gave `before` and the name is
/// hidden by the time that the name gives: that is the limit that is left, so nothing comes between the two.
pub(crate) fn is_named_between(before: &Stamp, after: &Stamp, from: SystemTime, to: SystemTime) -> bool {
    if (Stamp { changed: after.changed, ..*before }) != *after {
        return false;
    }
    let Ok(seconds) = u64::try_from(after.changed.0) else { return false };
    let Ok(nanos) = u32::try_from(after.changed.1) else { return false };
    let at = SystemTime::UNIX_EPOCH + Duration::new(seconds, nanos);
    at + crate::clock::TICK >= from && at <= to
}

/// The file at this path, open, its stamp, and whether its handle has a lease for reading ([`lease`]), where the store can
/// keep it ([`take_in_beside`]).
fn open_beside(path: &Path, device: u64) -> Option<(File, Stamp, bool)> {
    let file = fs::OpenOptions::new().read(true).custom_flags(libc::O_NOFOLLOW).open(path).ok()?;
    let there = file.metadata().ok()?;
    let fits = there.is_file()
        && there.mode() & 0o222 == 0
        && there.dev() == device
        && there.uid() == unsafe { libc::geteuid() };
    fits.then(|| {
        let is_leased = lease(&file, &there);
        (file, Stamp::of(&there), is_leased)
    })
}

/// Makes `to` another name of this open file, where nothing is at `to`. It names the file itself and not a path to it, which
/// can lead to another file by then: by the files that this thread has open, which can be others than those of the process.
fn link_open(file: &File, to: &Path) -> io::Result<()> {
    let from = CString::new(format!("/proc/thread-self/fd/{}", file.as_raw_fd())).map_err(io::Error::other)?;
    let to = CString::new(to.as_os_str().as_bytes()).map_err(io::Error::other)?;
    let follows = libc::AT_SYMLINK_FOLLOW;
    match unsafe { libc::linkat(libc::AT_FDCWD, from.as_ptr(), libc::AT_FDCWD, to.as_ptr(), follows) } {
        0 => Ok(()),
        _ => Err(io::Error::last_os_error()),
    }
}

/// How often [`check`] reads a file whose stamp moves during each read before it gives up.
const CHECK_READS: usize = 3;

/// Whether the file at this path has the content with this digest: its stamp after a whole read where it is, with its links
/// then. Its open handle has to show the same stamp before the read and after it, and not a look at the path, which can lead
/// to another file by then. Where the kernel gives the handle a lease for reading ([`lease`]), nobody opened the file for
/// writing or cut it while the lease still holds after the read: a time of a change that moved alone then is a name that
/// somebody made or removed, and says nothing of the bytes. Without a lease a stamp that moved during the read says nothing
/// of them either: the file is read again from its start, up to [`CHECK_READS`] times, and else it is an error, never other
/// bytes.
pub fn check(path: &Path, digest: &str) -> io::Result<Option<(Stamp, u64)>> {
    reading(path, || {
        let file = File::open(path)?;
        let is_leased = lease(&file, &file.metadata()?);
        for read in 0..CHECK_READS {
            let before = Stamp::of(&file.metadata()?);
            if read > 0 {
                // The clone shares the place at which the handle reads.
                io::Seek::seek(&mut &file, io::SeekFrom::Start(0))?;
            }
            let found = copy_from(file.try_clone()?, None, &mut |_| {})?;
            let after = file.metadata()?;
            let now = Stamp::of(&after);
            let holds = if is_leased && is_still_leased(&file) {
                Stamp { changed: before.changed, ..now } == before
            } else {
                now == before
            };
            if holds {
                return Ok((found == digest).then_some((now, after.nlink())));
            }
        }
        Err(io::Error::other("its stamp moved during each read"))
    })
}

/// Takes a lease for reading of this open file, where it says something and holds up nobody's work: until the file is closed
/// nobody opens it for writing or cuts it. A writer waits for that, or gets `EWOULDBLOCK` where it asks not to wait, and the
/// kernel tells the wait with a signal that does nothing by itself. It is held for the whole of [`check`], which can be the
/// read of a large file a few times, and no longer: the handle closes right after it, and the kernel ends it itself after its
/// own wait (`/proc/sys/fs/lease-break-time`), and then the read does not count.
///
/// Only a file that nobody may write gets one: the store's objects, and an output that is one more name of such a file. A
/// file that a person may write, as an input that he edits, never waits for a read of the engine. And only where the file
/// system sees every writer in a lease ([`has_true_leases`]). False where it gives none: somebody has the file open for
/// writing or mapped so, it is somebody else's, or it has no leases.
fn lease(file: &File, there: &Metadata) -> bool {
    there.mode() & 0o222 == 0 && lease_own(file)
}

/// Takes a lease for reading of this open file as [`lease`] does, whatever its mode: for a file of the store's own, which only
/// the store writes, so a writer who waits for it is nobody's work. False where the file system gives no true lease
/// ([`has_true_leases`]), or somebody has the file open for writing or mapped so: the store itself too, as the lease is no
/// lease then.
#[cfg(target_os = "linux")]
pub(crate) fn lease_own(file: &File) -> bool {
    // Which signal says that somebody waits for the lease (`fcntl(2)`); `libc` has no name for it.
    const F_SETSIG: libc::c_int = 10;
    if !has_true_leases(file) {
        return false;
    }
    let fd = file.as_raw_fd();
    unsafe {
        libc::fcntl(fd, F_SETSIG, libc::SIGURG) != -1
            && libc::fcntl(fd, libc::F_SETLEASE, libc::c_int::from(libc::F_RDLCK)) != -1
    }
}

/// No other system has such a lease.
#[cfg(not(target_os = "linux"))]
pub(crate) fn lease_own(_: &File) -> bool {
    false
}

/// Whether the file system of this open file sees each writer of it in a lease: one of the machine's own disks, or its
/// memory. On an overlay the kernel gives the lease to whoever asks, as a writer has the file below open, and a file system
/// of another machine never hears of a writer there.
#[cfg(target_os = "linux")]
fn has_true_leases(file: &File) -> bool {
    /// ext2, 3 and 4; XFS; Btrfs; tmpfs.
    const TRUE_LEASES: [i64; 4] = [0xEF53, 0x5846_5342, 0x9123_683E, 0x0102_1994];
    #[cfg(test)]
    if tests::NO_TRUE_LEASES.get() {
        return false;
    }
    let mut system = std::mem::MaybeUninit::<libc::statfs>::uninit();
    // SAFETY: the call writes no more than the struct.
    if unsafe { libc::fstatfs(file.as_raw_fd(), system.as_mut_ptr()) } != 0 {
        return false;
    }
    // SAFETY: the call wrote it.
    #[allow(clippy::unnecessary_cast)]
    let kind = unsafe { system.assume_init() }.f_type as i64;
    TRUE_LEASES.contains(&kind)
}

/// Whether the lease of [`lease`] still holds: nobody waits to open the file for writing or to cut it.
#[cfg(target_os = "linux")]
pub(crate) fn is_still_leased(file: &File) -> bool {
    unsafe { libc::fcntl(file.as_raw_fd(), libc::F_GETLEASE) == libc::c_int::from(libc::F_RDLCK) }
}

#[cfg(not(target_os = "linux"))]
pub(crate) fn is_still_leased(_: &File) -> bool {
    false
}

fn copy_from(from: impl Read, to: Option<&Path>, see: &mut (dyn FnMut(&[u8]) + Send)) -> io::Result<String> {
    copy_through(from, to.map(File::create).transpose()?, see)
}

/// Copies this file of the store into one that is open for writing, and gives the digest of what it wrote.
pub fn copy_object(from: &Path, to: &File) -> io::Result<String> {
    copy_through(File::open(from)?, Some(to), &mut |_| {})
}

fn copy_through(
    mut from: impl Read,
    mut to: Option<impl io::Write>,
    see: &mut (dyn FnMut(&[u8]) + Send),
) -> io::Result<String> {
    thread_local! {
        /// Most files are small, and to have so much memory anew for each costs more than to read it.
        static PART: Cell<Vec<u8>> = const { Cell::new(Vec::new()) };
    }
    let mut hash = Sha256::new();
    let mut part = PART.take();
    part.resize(1 << 17, 0);
    loop {
        let size = from.read(&mut part)?;
        if size == 0 {
            PART.set(part);
            return Ok(hex(hash));
        }
        profile::bytes(Class::Hash, size);
        hash.update(&part[..size]);
        see(&part[..size]);
        if let Some(to) = &mut to {
            to.write_all(&part[..size])?;
        }
    }
}

/// What a content is of.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    /// A file.
    File,
    /// A file that may be executed.
    Program,
    /// A directory.
    Tree,
    /// A symbolic link, which the store has in the content itself ([`link_target`]).
    Link,
}

/// What a content is of, and its digest. A link's has none: it is the content itself.
pub fn kind_of(content: &str) -> (Kind, &str) {
    if link_target(content).is_some() {
        return (Kind::Link, content);
    }
    match (content.strip_prefix("tree "), content.strip_suffix(" x")) {
        (Some(digest), _) => (Kind::Tree, digest),
        (None, Some(digest)) => (Kind::Program, digest),
        (None, None) => (Kind::File, content),
    }
}

/// The question to which this content of a path is the answer.
pub fn question_of(path: &str, content: &str) -> Question {
    match kind_of(content).0 {
        Kind::Tree => Question::Tree(path.to_owned()),
        Kind::File | Kind::Program => Question::File(path.to_owned()),
        Kind::Link => Question::Link(path.to_owned()),
    }
}

/// What one read of a file gave.
struct OneRead {
    content: String,
    /// Whether somebody had the file open for writing: then it is of what was there now, and the stamp of the file does not say for
    /// how long.
    is_held: bool,
    /// The stamp of the file that was opened. A link on the way can lead elsewhere for as long as the read takes, and then a look at
    /// the path before the read and one after it both find another file than was read.
    opened: Option<Stamp>,
}

/// What a digest in a content is of.
pub enum Object<'a> {
    /// A file, by its path.
    File(&'a Path),
    /// The list of a directory.
    List(&'a [u8]),
}

impl Object<'_> {
    /// Its digest. Fails with [`ErrorKind::ResourceBusy`] where somebody writes to the file, or can, and where this process has
    /// it open and can't read it without a loss. The error says which.
    pub fn digest(&self) -> io::Result<String> {
        match self {
            Self::File(path) => reading(path, || match open(path)? {
                (_, true) => Err(io::Error::new(ErrorKind::ResourceBusy, WRITTEN_TO)),
                (file, false) => copy_from(file, None, &mut |_| {}),
            }),
            Self::List(bytes) => Ok(digest(bytes)),
        }
    }

    /// Its digest, and with it what the read tells of a file. Nobody waits here for a program that is just being started
    /// ([`open`]): the digest is right all the same, and costs one more read at most. Fails where this process may not open the
    /// file.
    fn read(&self) -> io::Result<OneRead> {
        match self {
            Self::File(path) => reading(path, || {
                let file = File::open(path)?;
                let opened = Some(Stamp::of(&file.metadata()?));
                // Before the first byte: a write that begins later moves the time.
                let is_held = is_written_to(path, &file);
                Ok(OneRead { content: copy_from(file, None, &mut |_| {})?, is_held, opened })
            }),
            Self::List(bytes) => Ok(OneRead { content: digest(bytes), is_held: false, opened: None }),
        }
    }
}

/// The content of the file or directory at a path. `digest` gives the digest of each part.
pub fn content(path: &Path, digest: &mut dyn FnMut(Object) -> io::Result<String>) -> io::Result<String> {
    content_where(path, &mut |object, _| digest(object)).map_err(|unread| unread.error)
}

/// A part of a file or directory that can't be read, and why.
#[derive(Debug)]
pub struct Unread {
    /// The path of the part, as the error of the system names it.
    pub path: PathBuf,
    /// Why it can't be read.
    pub error: io::Error,
}

/// [`content`], and where it fails, the part at which it does. `digest` gets with each object what the look at it found:
/// a file's own, and a list's that of its directory.
fn content_where(
    path: &Path,
    digest: &mut dyn FnMut(Object, &Metadata) -> io::Result<String>,
) -> std::result::Result<String, Unread> {
    // Nothing is left out, so there always is one.
    content_but_for(path, &|_| Whose::Others, digest).map(Option::unwrap_or_default)
}

/// Whose something in a tree is ([`World::is_but_for_own`]).
enum Whose {
    /// A unit changed, made or removed this, and all below it counts as changed by it.
    Own,
    /// It only made this directory. What is in there can be of others.
    Made,
    Others,
}

/// [`content_where`] without what is a unit's own. `None` for a directory that it only made and in which nothing is of others.
fn content_but_for(
    path: &Path,
    whose: &dyn Fn(&Path) -> Whose,
    digest: &mut dyn FnMut(Object, &Metadata) -> io::Result<String>,
) -> std::result::Result<Option<String>, Unread> {
    let there = fs::metadata(path).map_err(unread(path))?;
    if there.is_file() {
        let content = digest(Object::File(path), &there).map_err(unread(path))?;
        return Ok(Some(content + if is_executable(&there) { " x" } else { "" }));
    }
    if !there.is_dir() {
        return Err(unread(path)(io::Error::other(format!("{} is no file and no directory", path.display()))));
    }
    let mut list = Vec::new();
    for entry in names(path).map_err(unread(path))? {
        let part = entry.path();
        if matches!(whose(&part), Whose::Own) {
            continue;
        }
        let content = if entry.file_type().map_err(unread(&part))?.is_symlink() {
            [LINK, fs::read_link(&part).map_err(unread(&part))?.as_os_str().as_bytes()].concat()
        } else {
            let Some(content) = content_but_for(&part, whose, digest)? else { continue };
            content.into_bytes()
        };
        add(&mut list, &entry.file_name().into_vec());
        add(&mut list, &content);
    }
    if list.is_empty() && matches!(whose(path), Whose::Made) {
        return Ok(None);
    }
    digest(Object::List(&list), &there).map(|list| Some(format!("tree {list}"))).map_err(unread(path))
}

/// The first part of what is at this path that can't be read, for another reason than that it is not there, if there is one.
pub(crate) fn unread_at(path: &Path) -> Option<Unread> {
    content_where(path, &mut |object, _| object.read().map(|read| read.content))
        .err()
        .filter(|unread| !is_gone(&unread.error))
}

fn is_gone(error: &io::Error) -> bool {
    matches!(error.kind(), ErrorKind::NotFound | ErrorKind::NotADirectory)
}

/// Names the part where an error is.
fn unread<'a>(path: &'a Path) -> impl FnOnce(io::Error) -> Unread + 'a {
    move |error| Unread { path: path.to_owned(), error }
}

/// The name and the content of each entry of a list, or `None` where the bytes are no list.
pub fn read_list(mut list: &[u8]) -> Option<Vec<(Vec<u8>, Vec<u8>)>> {
    let mut entries = Vec::new();
    while !list.is_empty() {
        entries.push((take(&mut list)?, take(&mut list)?));
    }
    Some(entries)
}

fn add(list: &mut Vec<u8>, part: &[u8]) {
    list.extend_from_slice(&(part.len() as u64).to_le_bytes());
    list.extend_from_slice(part);
}

fn take(list: &mut &[u8]) -> Option<Vec<u8>> {
    let (size, rest) = list.split_first_chunk::<8>()?;
    let (part, rest) = rest.split_at_checked(usize::try_from(u64::from_le_bytes(*size)).ok()?)?;
    *list = rest;
    Some(part.to_vec())
}

/// The execute bit that a file's content counts with: its owner's, as git keeps it. The bits of the group and of the others
/// differ between two checkouts of one commit.
fn is_executable(there: &Metadata) -> bool {
    there.permissions().mode() & 0o100 != 0
}

/// Whether somebody may run this file: what a search along `PATH` stops at.
fn runs(there: &Metadata) -> bool {
    there.permissions().mode() & 0o111 != 0
}

fn names(path: &Path) -> io::Result<Vec<fs::DirEntry>> {
    let mut entries = fs::read_dir(path)?.collect::<io::Result<Vec<_>>>()?;
    entries.sort_by_cached_key(fs::DirEntry::file_name);
    Ok(entries)
}

/// The parts of a path, each as a name, with `/` for the root and `..` for the directory above.
fn parts(path: &Path) -> impl Iterator<Item = OsString> + '_ {
    path.components().filter_map(|part| match part {
        Component::RootDir => Some(OsString::from("/")),
        Component::ParentDir => Some(OsString::from("..")),
        Component::CurDir | Component::Prefix(_) => None,
        Component::Normal(name) => Some(name.to_owned()),
    })
}

/// How an answer is once the outputs that are foreseen to be put back are there.
enum Overlay {
    /// As the disk has it now.
    Disk,
    /// This one.
    Is(Answer),
    /// Nobody can tell, because of what this unit puts back, where that is known.
    Untold(Option<String>),
    /// That of this question: a link that the start of the run puts leads to the place that it is about.
    Again(Question),
}

/// The same question about another path, where it is one about a path and the path is a text.
fn about(question: &Question, path: &Path) -> Option<Question> {
    let path = path.to_str()?.to_owned();
    Some(match question {
        Question::File(_) => Question::File(path),
        Question::Link(_) => Question::Link(path),
        Question::Dir(_) => Question::Dir(path),
        Question::DirWithout(_, without) => Question::DirWithout(path, without.clone()),
        Question::OthersIn(_, without) => Question::OthersIn(path, without.clone()),
        Question::May(_, what) => Question::May(path, what.clone()),
        Question::Tree(_) => Question::Tree(path),
        _ => return None,
    })
}

fn dir(path: &Path, without: &[String]) -> io::Result<String> {
    let mut list = Vec::new();
    for entry in names(path)? {
        let name = entry.file_name().into_vec();
        if without.iter().all(|other| other.as_bytes() != name) {
            add(&mut list, &name);
            add(&mut list, kind(entry.file_type()?).as_bytes());
        }
    }
    Ok(digest(&list))
}

fn link(path: &Path) -> io::Result<String> {
    let there = fs::symlink_metadata(path)?.file_type();
    if !there.is_symlink() {
        return Ok(kind(there).to_owned());
    }
    Ok(link_content(read_link(path)?.as_os_str().as_bytes()))
}

fn kind(there: FileType) -> &'static str {
    match there {
        _ if there.is_dir() => "directory",
        _ if there.is_file() => "file",
        _ if there.is_symlink() => "link",
        _ if there.is_char_device() => "character device",
        _ if there.is_block_device() => "block device",
        _ if there.is_fifo() => "pipe",
        _ => "socket",
    }
}

/// Whether a path is in one of the trees that the kernel makes up. It forgets such a file when memory is short, and gives it
/// a new time when somebody looks it up again.
fn is_made_up(path: &Path) -> bool {
    ["/proc", "/sys"].iter().any(|tree| path.starts_with(tree))
}

/// Whether this directory is on an overlay, had no name come or go since this time, and has an entry that is newer. The
/// first write below that entry from below copied it into the layer on top then, which gave the directory a new time of a change and
/// its old time of the last write back (`ovl_do_copy_up` in `fs/overlayfs/copy_up.c`, Linux 6.6 to 7.0). A new name for the directory
/// gives it only the new time as well: whether it had one is for the directory above to say, which a new name changes too.
fn is_copied_up_in(dir: &Path, there: &Metadata, time: SystemTime) -> bool {
    const OVERLAY: i64 = 0x794C_7630;
    let is_new = |entry: &fs::DirEntry| entry.metadata().and_then(|it| it.created()).is_ok_and(|at| at >= time);
    let is_layered = || {
        let Ok(path) = CString::new(dir.as_os_str().as_bytes()) else { return false };
        let mut system = std::mem::MaybeUninit::<libc::statfs>::uninit();
        // SAFETY: the call writes no more than the struct, and it is read only where the call wrote it.
        #[allow(clippy::unnecessary_cast)]
        let kind = (unsafe { libc::statfs(path.as_ptr(), system.as_mut_ptr()) } == 0)
            .then(|| unsafe { system.assume_init() }.f_type as i64);
        kind == Some(OVERLAY)
    };
    !crate::clock::is_since((there.mtime(), there.mtime_nsec()), time)
        && is_layered()
        && fs::read_dir(dir).is_ok_and(|entries| entries.flatten().any(|entry| is_new(&entry)))
}

/// Each byte as one letter: what the kernel says holds names that need not be text, and two such names stay two.
fn letters(said: &[u8]) -> String {
    said.iter().copied().map(char::from).collect()
}

/// For whom and where the kernel's answer about a right holds: the user with its groups and capabilities, and each mount
/// with its options, as one digest. `None` where nobody can say.
fn whose_rights() -> Option<String> {
    let read = |name: &str| fs::read(Path::new("/proc/thread-self").join(name)).ok().map(|said| letters(&said));
    let status = read("status")?;
    let is_of_user = |line: &&str| ["Uid:", "Gid:", "Groups:", "CapEff:"].iter().any(|word| line.starts_with(word));
    let user: Vec<&str> = status.lines().filter(is_of_user).collect();
    // The numbers of a mount and of the one above it are others in each container.
    let mounts = read("mountinfo")?;
    let mounts: Vec<&str> = mounts.lines().filter_map(|line| line.splitn(3, ' ').nth(2)).collect();
    let all = [user.join("\n"), read("uid_map")?, read("gid_map")?, mounts.join("\n")];
    Some(digest(all.join("\n\n").as_bytes()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::apart::{Opens, set};
    use crate::makers::Makers;
    use crate::start::tests::{NOBODY_STANDS, NOBODY_TELLS};

    thread_local! {
        /// The directories of which a test says that they are another one ([`dir_number`]).
        pub static MOUNTED: RefCell<BTreeMap<PathBuf, PathBuf>> = const { RefCell::new(BTreeMap::new()) };
        /// Whether a test says that the file system's leases see no writer, as on an overlay ([`has_true_leases`]).
        pub static NO_TRUE_LEASES: Cell<bool> = const { Cell::new(false) };
    }

    /// A lease for a read is taken only of a file that nobody may write and nobody has open to write, and only where the
    /// file system sees each writer in it: never one of a file that its owner may write, as an input that he edits.
    #[test]
    fn a_lease_for_a_read_is_taken_only_where_it_says_something_and_holds_up_nobody() {
        let dir = std::env::temp_dir().join(format!("incremental-lease-{}", std::process::id()));
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("file");
        fs::write(&path, "x").unwrap();
        let leases = |path: &Path| {
            let file = File::open(path).unwrap();
            lease(&file, &file.metadata().unwrap())
        };
        let is_true = has_true_leases(&File::open(&path).unwrap());
        if !is_true {
            eprintln!("UNKNOWN: the file system of {} sees no writer in a lease here", dir.display());
        }
        let mut wrong = Vec::new();
        if leases(&path) {
            wrong.push("a lease of a file that its owner may write");
        }
        let writer = fs::OpenOptions::new().write(true).open(&path).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o444)).unwrap();
        if leases(&path) {
            wrong.push("a lease of a file that somebody has open to write");
        }
        drop(writer);
        // A process that another test makes has the file open to write too, until its program starts or it ends.
        let until = Instant::now() + Duration::from_secs(20);
        while leases(&path) != is_true && Instant::now() < until {
            std::thread::sleep(Duration::from_millis(5));
        }
        if leases(&path) != is_true {
            wrong
                .push("a lease or none, against the file system, of a file that nobody may write or has open to write");
        }
        NO_TRUE_LEASES.set(true);
        if leases(&path) {
            wrong.push("a lease where the leases of the file system see no writer");
        }
        NO_TRUE_LEASES.set(false);
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
        fs::remove_dir_all(&dir).unwrap();
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// `way` is the directory `out` once more, as over a mount: no text says so. Whoever makes something there by the one path is
    /// found by the other, whichever was met first and however much is there by then.
    #[test]
    fn a_place_over_a_mount_is_found_by_each_path_to_it() {
        let mut wrong = Vec::new();
        for (case, there, one, other, is_same) in [
            ("a file", "", "x", "x", true),
            ("another file", "", "x", "y", false),
            ("a directory that is not there yet", "", "d/x", "d/x", true),
            ("a directory that is there", "d", "d/x", "d/x", true),
            ("in a whole directory", "d", "d", "d/x", true),
            ("in a whole directory that is not there yet", "", "d", "d/sub/x", true),
            ("around a file", "d/sub", "d/sub/x", "d", true),
            ("beside a directory", "d", "d", "e/x", false),
        ] {
            for [first, second] in [["out", "way"], ["way", "out"]] {
                // What else was asked before: nothing, the first one's own directory, or that of the other path.
                for before in [None, Some(first), Some(second)] {
                    let root = std::env::temp_dir().join(format!("incremental-mounted-{}", std::process::id()));
                    let twins = [["way", "out"], ["way/d", "out/d"], ["way/d/sub", "out/d/sub"]];
                    MOUNTED.set(twins.map(|[way, out]| (root.join(way), root.join(out))).into());
                    ["out", "way"].iter().for_each(|dir| fs::create_dir_all(root.join(dir).join(there)).unwrap());
                    let world = World::new(&root);
                    let (mut ways, mut makers) = (Ways::new(&world), Makers::default());
                    if let Some(before) = before {
                        ways.of_output(root.join(before).join(there).join("before"));
                    }
                    let made = ways.of_output(root.join(first).join(one));
                    made.as_output().for_each(|at| makers.insert(at, &"one".into()));
                    let at = ways.of_output(root.join(second).join(other));
                    let output = at.as_output().any(|at| makers.other(at, "two") == Some("one"));
                    let question = Question::File(format!("{second}/{other}"));
                    let is_read = ways.of(&question).unwrap().is_in(&made);
                    // Nobody who reads a directory reads what is made in it, by this alone.
                    let reads = is_same && one != "d/sub/x";
                    if (output, is_read) != (is_same, reads) {
                        wrong.push(format!("{case}, {first} first, {before:?} before: {output} {is_read}"));
                    }
                    fs::remove_dir_all(&root).unwrap();
                }
            }
        }
        MOUNTED.set(BTreeMap::new());
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// The number of a directory that is gone goes to a new one. The two are not one place, and the new one is found by its own
    /// path from then on.
    #[test]
    fn a_directory_with_the_number_of_one_that_is_gone_is_another_place() {
        let root = std::env::temp_dir().join(format!("incremental-number-gone-{}", std::process::id()));
        fs::create_dir_all(root.join("old")).unwrap();
        fs::create_dir_all(root.join("new")).unwrap();
        MOUNTED.set([(root.join("new"), root.join("old"))].into());
        let world = World::new(&root);
        let mut ways = Ways::new(&world);
        let mut paths = |of: &str| ways.of_output(root.join(of)).as_output().map(Path::to_owned).collect::<Vec<_>>();
        assert_eq!(paths("old/x"), [root.join("old/x")]);
        // As the file system would do it: `old` is another one now, and `new` has its number.
        let number = root.join("number");
        fs::rename(root.join("old"), &number).unwrap();
        fs::create_dir_all(root.join("old")).unwrap();
        MOUNTED.set([(root.join("new"), number)].into());
        assert_eq!(paths("new/x"), [root.join("new/x")]);
        MOUNTED.set(BTreeMap::new());
        fs::remove_dir_all(&root).unwrap();
    }

    /// A write can go on behind the time that the file got when it began. The kernel tells who writes only to the owner of a
    /// file, so what is read of a file of somebody else that has just changed is no digest for its stamp.
    ///
    /// The kernel can write the page out to the disk at any moment, and the next letter moves the time then. That shows nothing, so
    /// the scene starts over.
    #[test]
    fn a_file_that_has_just_changed_is_read_again_where_nobody_tells_who_writes_to_it() {
        let shown = (0..10).any(|_| a_file_changes_behind_its_time_where_nobody_tells());
        assert!(shown, "the write moved the time in each of ten scenes, so this shows nothing");
    }

    fn a_file_changes_behind_its_time_where_nobody_tells() -> bool {
        let root = std::env::temp_dir().join(format!("incremental-untold-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("file"), "a").unwrap();
        let file = File::options().read(true).write(true).open(root.join("file")).unwrap();
        let (rights, how) = (libc::PROT_READ | libc::PROT_WRITE, libc::MAP_SHARED);
        let map = unsafe { libc::mmap(std::ptr::null_mut(), 1, rights, how, file.as_raw_fd(), 0) };
        assert_ne!(map, libc::MAP_FAILED);
        // After the first letter the page can be written to, and no later one moves the time.
        let put = |letter: u8| unsafe { map.cast::<u8>().write_volatile(letter) };
        put(b'b');
        std::thread::sleep(6 * TICK);
        set(Opens::Here);
        NOBODY_TELLS.set(true);
        let world = World::new(&root);
        let is = |letter: u8| Some(Answer::Found(digest(&[letter])));
        let answer = || world.answer(&Question::File("file".to_owned()));
        let before = Stamp::of(&file.metadata().unwrap());
        assert_eq!(answer(), is(b'b'));
        put(b'c');
        let is_shown = Stamp::of(&file.metadata().unwrap()) == before;
        if is_shown {
            assert_eq!(answer(), is(b'c'), "what the file held before");
        }
        NOBODY_TELLS.set(false);
        set(Opens::Apart);
        assert_eq!(unsafe { libc::munmap(map, 1) }, 0);
        fs::remove_dir_all(&root).unwrap();
        is_shown
    }

    /// What a plug-in read whole, and what the store read of an output to keep it, stands for the stamp by the same rule as what the
    /// engine read: at once, once the file is old enough, or after one more read.
    #[test]
    fn what_another_one_read_of_a_file_holds_for_its_stamp_only_where_one_read_is_enough() {
        use crate::message::{Read, Stamped};
        let root = std::env::temp_dir().join(format!("incremental-read-by-another-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        let path = root.join("file");
        fs::write(&path, "a").unwrap();
        std::thread::sleep(6 * TICK);
        let there = fs::metadata(&path).unwrap();
        let Stamp { file: (device, inode), size, mode, changed, modified } = Stamp::of(&there);
        let stamped = Stamped { device, inode, size, mode, changed, modified };
        let at = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos();
        let content = content(&path, &mut |object| object.digest()).unwrap();
        let read = Read {
            path: "file".to_owned(),
            before: stamped,
            after: stamped,
            at: u64::try_from(at).unwrap(),
            written_to: false,
            content: content.clone(),
        };
        // Whether it holds now, and whether it is kept as the first of two reads.
        let taken = |by: &dyn Fn(&World)| {
            let world = World::new(&root);
            by(&world);
            let seen = world.seen().clone();
            assert!(seen.files.values().all(|known| known.content.as_ref() == Some(&content)), "{seen:?}");
            assert!(seen.once.values().all(|once| once.content == content && u128::from(once.at) >= at / 1_000_000));
            let is = (seen.files.contains_key(&path), seen.once.contains_key(&path));
            assert_eq!(world.learned(), is.0 || is.1);
            is
        };
        let by_plug_in = |world: &World| world.learn_read(std::slice::from_ref(&read)).unwrap();
        let by_store = |world: &World| world.kept(&path, &there, &content);
        for (stands_after, plug_in, store) in [
            (Some(0), (true, false), (true, false)),
            (Some(1), (true, false), (false, false)),
            (Some(60_000), (false, false), (false, false)),
            (None, (false, true), (false, true)),
        ] {
            NOBODY_STANDS.set(Some(stands_after));
            assert_eq!((taken(&by_plug_in), taken(&by_store)), (plug_in, store), "{stands_after:?}");
        }
        NOBODY_STANDS.set(None);
        fs::remove_dir_all(&root).unwrap();
    }

    /// The store makes two names of one file, one after the other, and a third one of another file. What is known of each holds with
    /// its stamp after them: for who asks about the one file, and for who takes all that is known. A stamp that no such step left is a
    /// change.
    #[test]
    fn what_is_known_of_a_file_follows_each_name_that_the_store_made_of_it() {
        let stamp = |inode, changed| Stamp {
            file: (1, inode),
            size: 1,
            mode: 0o100_444,
            changed: (changed, 0),
            modified: (1, 0),
        };
        let world = World::new("/nowhere");
        let path = |name: &str| PathBuf::from("/nowhere").join(name);
        let of = |stamp| Known::content(stamp, digest(b"x"));
        let files = [("a", stamp(7, 10)), ("b", stamp(7, 20)), ("c", stamp(8, 10)), ("d", stamp(9, 10))];
        let files = files.map(|(name, stamp)| (path(name), of(stamp))).into();
        world.remember(Stamps { files, ..Stamps::default() });
        assert!(!world.learned());
        world.named(&stamp(7, 10), &stamp(7, 20));
        world.named(&stamp(7, 20), &stamp(7, 30));
        world.named(&stamp(8, 11), &stamp(8, 12));
        assert!(world.is_ours(&stamp(7, 10), &stamp(7, 30)) && world.is_ours(&stamp(7, 20), &stamp(7, 30)));
        assert!(!world.is_ours(&stamp(7, 10), &stamp(7, 31)) && !world.is_ours(&stamp(8, 10), &stamp(8, 12)));
        assert!(world.learned(), "later runs get them");
        let seen = |name: &str| world.seen().files[&path(name)].stamp;
        assert_eq!(["a", "b", "c", "d"].map(seen), [stamp(7, 30), stamp(7, 30), stamp(8, 10), stamp(9, 10)]);
        world.named(&stamp(7, 30), &stamp(7, 40));
        assert_eq!(seen("a"), stamp(7, 40), "also after somebody took them");
    }

    /// The looks at the path before and after such a read find the same file, and it is not the one that was read.
    #[test]
    fn what_was_read_while_a_link_led_elsewhere_for_a_moment_is_not_kept_for_the_file_to_which_it_leads() {
        let root = std::env::temp_dir().join(format!("incremental-elsewhere-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&root).unwrap();
        let (link, new) = (root.join("link"), root.join("new"));
        let lead = |to: &str| {
            std::os::unix::fs::symlink(to, &new).unwrap();
            fs::rename(&new, &link).unwrap();
        };
        fs::write(root.join("one"), "1").unwrap();
        fs::write(root.join("two"), "2").unwrap();
        lead("one");
        std::thread::sleep(6 * TICK);
        for is_turned in [false, true] {
            let world = World::new(&root);
            let read = || {
                if is_turned {
                    lead("two");
                }
                let read = Object::File(&link).read();
                lead("one");
                read
            };
            let there = fs::metadata(&link).unwrap();
            let found = world.known(&link, &there, SystemTime::now(), read, || false).unwrap();
            assert_eq!(found, digest(if is_turned { b"2" } else { b"1" }), "UNKNOWN: the read was of the other file");
            let is_kept = world.seen().files.get(&link).is_some_and(|known| known.content.is_some());
            assert_eq!(is_kept, !is_turned, "kept for the stamp of the file to which the link leads");
        }
        fs::remove_dir_all(&root).unwrap();
    }

    /// Where nobody can tell who writes to a file, what one read gave holds for its stamp once a later read gives the same, and until
    /// then each run reads the file. Where the file only has to be old enough, one read is enough then.
    #[test]
    fn a_content_holds_for_its_stamp_after_a_second_read_or_once_the_file_is_old_where_that_is_enough() {
        let root = std::env::temp_dir().join(format!("incremental-again-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        let path = root.join("file");
        fs::write(&path, "a").unwrap();
        std::thread::sleep(6 * TICK);
        set(Opens::Here);
        // What a run has that begins with these stamps and reads the file so many seconds from now: how often it read the file, what it
        // keeps, and whether that is news.
        let look = |stamps: &Stamps, later: u64| {
            let world = World::new(&root);
            world.remember(stamps.clone());
            let mut reads = 0;
            let read = || {
                reads += 1;
                let content = content(&path, &mut |object| object.digest())?;
                Ok(OneRead { content, is_held: false, opened: None })
            };
            let looked = SystemTime::now() + Duration::from_secs(later);
            let found = world.known(&path, &fs::metadata(&path).unwrap(), looked, read, || false).unwrap();
            assert_eq!(found, digest(b"a"));
            let seen = world.seen().clone();
            (seen, reads, world.learned())
        };
        let nothing = Stamps::default();
        let holds = |stamps: &Stamps| stamps.once.is_empty() && stamps.files.contains_key(&path);
        let is_open = |stamps: &Stamps| stamps.files.is_empty() && stamps.once.contains_key(&path);
        // The first read as if it had been this much earlier.
        let earlier = |stamps: &Stamps, ms: u64| {
            let mut stamps = stamps.clone();
            stamps.once.values_mut().for_each(|once| once.at -= ms);
            stamps
        };
        NOBODY_STANDS.set(Some(None));
        let (first, reads, is_news) = look(&nothing, 0);
        assert_eq!((reads, is_news, is_open(&first)), (1, true, true), "{first:?}");
        assert_eq!(look(&first, 100), (first.clone(), 1, false), "too soon after the first read");
        let early = earlier(&first, AGAIN_MS / 2);
        assert_eq!(look(&early, 100), (early.clone(), 1, false), "too soon after the first read");
        let early = earlier(&first, AGAIN_MS);
        assert_eq!(look(&early, 0), (early.clone(), 1, false), "the write of the file can still go on");
        let (known, reads, is_news) = look(&early, 100);
        assert_eq!((reads, is_news, holds(&known)), (1, true, true), "{known:?}");
        assert_eq!(look(&known, 0), (known.clone(), 0, false), "nothing is read any more");
        let mut other = early.clone();
        other.once.values_mut().for_each(|once| once.content = digest(b"b"));
        let (anew, reads, is_news) = look(&other, 100);
        assert_eq!((reads, is_news, is_open(&anew)), (1, true, true), "it held something else at the first read");
        assert_eq!(anew.once[&path].content, digest(b"a"));
        assert!(anew.once[&path].at >= first.once[&path].at);
        let mut ahead = first.clone();
        ahead.once.values_mut().for_each(|once| once.at += 60 * AGAIN_MS);
        let (anew, ..) = look(&ahead, 100);
        assert!(anew.once[&path].at < ahead.once[&path].at, "the clock was put back since the first read");
        // One run takes what another one found: a first read stays the first, and ends once the content holds.
        let mut taken = early.clone();
        taken.take(first.clone());
        assert_eq!(taken, early);
        taken.take(known.clone());
        assert_eq!(taken, known);
        taken.take(first.clone());
        assert_eq!(taken, known);

        NOBODY_STANDS.set(Some(Some(60_000)));
        assert_eq!(look(&nothing, 50), (nothing.clone(), 1, false), "the file is young");
        let (known, reads, is_news) = look(&nothing, 70);
        assert_eq!((reads, is_news, holds(&known)), (1, true, true), "{known:?}");

        // Of a file of somebody else the kernel says nothing.
        NOBODY_TELLS.set(true);
        for stands_after in [None, Some(60_000)] {
            NOBODY_STANDS.set(Some(stands_after));
            assert_eq!(look(&nothing, 0), (nothing.clone(), 1, false), "the write of the file can still go on");
            assert!(holds(&look(&nothing, 20).0));
        }
        NOBODY_TELLS.set(false);
        NOBODY_STANDS.set(Some(Some(0)));
        assert!(holds(&look(&nothing, 0).0));
        NOBODY_STANDS.set(None);
        set(Opens::Apart);
        fs::remove_dir_all(&root).unwrap();
    }

    /// Whatever kind of look it was, and whether looks were kept then or not, what is another thing now is found: a run in
    /// which a unit wrote where it does not say so rests on that.
    #[test]
    fn what_is_another_thing_now_is_found_however_it_was_looked_at() {
        let root = std::env::temp_dir().join(format!("incremental-another-{}", std::process::id()));
        let file = |path: &str| Question::File(path.to_owned());
        let (dir, tree) = (Question::Dir("dir".to_owned()), Question::Tree("dir".to_owned()));
        let of = |question: &Question| {
            let question = question.clone();
            Box::new(move |world: &World| drop(world.answer(&question))) as Box<dyn Fn(&World)>
        };
        let since = |question: &Question| {
            let question = question.clone();
            Box::new(move |world: &World| {
                let now = Moment::now(SystemTime::now());
                assert_eq!(world.since(&question, now, true), Since::Same, "{question:?}");
            }) as Box<dyn Fn(&World)>
        };
        let write = |path: &'static str| {
            let root = root.clone();
            Box::new(move || fs::write(root.join(path), "another").unwrap()) as Box<dyn Fn()>
        };
        let mode = {
            let root = root.clone();
            Box::new(move || fs::set_permissions(root.join("a"), fs::Permissions::from_mode(0o600)).unwrap())
        };
        let leads = {
            let link = root.join("link");
            Box::new(move || {
                fs::remove_file(&link).unwrap();
                std::os::unix::fs::symlink("dir", &link).unwrap();
            })
        };
        type Case<'a> = (&'a str, Box<dyn Fn(&World)>, Box<dyn Fn()>, Option<&'a str>);
        let cases: Vec<Case> = vec![
            ("nothing", of(&file("a")), Box::new(|| ()), None),
            ("a file", of(&file("a")), write("a"), Some("a")),
            ("a file that was not there", of(&file("new")), write("new"), Some("new")),
            ("a right", of(&Question::May("a".to_owned(), "write".to_owned())), mode, Some("a")),
            ("where a link leads", of(&Question::Link("link".to_owned())), leads, Some("link")),
            ("an entry", of(&dir), write("dir/new"), Some("dir")),
            ("an entry, by the times", since(&dir), write("dir/new"), Some("dir")),
            ("a file in a tree", of(&tree), write("dir/deep/file"), Some("dir")),
            ("a file in a tree, by the times", since(&tree), write("dir/deep/file"), Some("dir/deep/file")),
            ("an entry in a tree", of(&tree), write("dir/deep/new"), Some("dir")),
            ("an entry in a tree, by the times", since(&tree), write("dir/deep/new"), Some("dir/deep")),
            ("an entry on the way", of(&file("dir/deep/file")), write("dir/deep/new"), None),
            ("an entry on the way, by the times", since(&file("dir/deep/file")), write("dir/deep/new"), None),
        ];
        for (name, look, edit, expected) in &cases {
            for is_kept in [true, false] {
                let _ = fs::remove_dir_all(&root);
                fs::create_dir_all(root.join("dir/deep")).unwrap();
                fs::write(root.join("a"), "1").unwrap();
                fs::write(root.join("dir/deep/file"), "1").unwrap();
                std::os::unix::fs::symlink("a", root.join("link")).unwrap();
                std::thread::sleep(2 * TICK);
                let began = || {
                    let world = World::new(&root);
                    world.keep_all();
                    if is_kept {
                        world.share_looks();
                        world.begin_looks(Moment::now(SystemTime::now()));
                    }
                    world
                };
                let what = format!("{name}, looks kept: {is_kept}");
                let expected = expected.map(|path| root.join(path));
                let world = began();
                look(&world);
                assert_eq!(world.found_another(|_, _| false), None, "{what}: before the edit");
                edit();
                assert_eq!(world.found_another(|path, _| Some(path) == expected.as_deref()), None, "{what}: known");
                assert_eq!(world.found_another(|_, _| false), expected, "{what}");
                assert_eq!(world.found_another(|_, _| false), None, "{what}: it was told, and all begins anew");
            }
        }
        // It was another one in between, when somebody asked too, and is now what it was at first.
        for is_kept in [true, false] {
            for question in [file("passing"), Question::Tree("dir".to_owned())] {
                let world = World::new(&root);
                world.keep_all();
                let (passing, inner) = (root.join("passing"), root.join("dir/deep/file"));
                fs::write(&inner, "1").unwrap();
                for turn in 0..2 {
                    if turn == 1 {
                        fs::write(&passing, "2").unwrap();
                        fs::write(&inner, "2").unwrap();
                    }
                    if is_kept {
                        world.share_looks();
                        world.begin_looks(Moment::now(SystemTime::now()));
                    }
                    world.answer(&question);
                    world.moved();
                }
                fs::remove_file(&passing).unwrap();
                fs::write(&inner, "1").unwrap();
                world.answer(&question);
                assert!(world.found_another(|_, _| false).is_some(), "{question:?}, looks kept: {is_kept}");
            }
        }
        // A change that is known at a time says nothing of one after it, whether the look in between found another thing or not.
        for is_kept in [true, false] {
            for question in [file("known"), Question::Dir("known-dir".to_owned())] {
                for (known, is_seen) in [("another", false), ("another", true), ("the same", false), ("the same", true)]
                {
                    let (path, dir) = (root.join("known"), root.join("known-dir"));
                    let write = |text: &str| {
                        let entry = if text == "1" { "one" } else { text };
                        fs::write(&path, text).unwrap();
                        fs::create_dir_all(dir.join(entry)).unwrap();
                    };
                    let _ = fs::remove_dir_all(&dir);
                    write("1");
                    std::thread::sleep(2 * TICK);
                    let world = World::new(&root);
                    world.keep_all();
                    let look = || {
                        if is_kept {
                            world.share_looks();
                            world.begin_looks(Moment::now(SystemTime::now()));
                        }
                        world.answer(&question);
                        world.moved();
                    };
                    look();
                    if known == "another" {
                        write("2");
                    }
                    let ended = SystemTime::now();
                    look();
                    let what = format!("{question:?}, {known}, seen: {is_seen}, looks kept: {is_kept}");
                    assert_eq!(world.found_another(|_, then| ended > then), None, "{what}");
                    write("3");
                    // Whoever looks then sees the change, and those who looked before did not.
                    if is_seen {
                        look();
                    }
                    assert!(world.found_another(|_, then| ended > then).is_some(), "{what}");
                }
            }
        }
        // The times of a directory said what it holds, and an entry came between two looks. Only one that came after what is
        // known counts, and none does where the directory is only on the way.
        for is_kept in [true, false] {
            for (question, is_listed) in [(Question::Dir("times".to_owned()), true), (file("times/one"), false)] {
                for is_known in [true, false] {
                    let dir = root.join("times");
                    let _ = fs::remove_dir_all(&dir);
                    fs::create_dir_all(&dir).unwrap();
                    fs::write(dir.join("one"), "1").unwrap();
                    std::thread::sleep(2 * TICK);
                    let world = World::new(&root);
                    world.keep_all();
                    let look = || {
                        if is_kept {
                            world.share_looks();
                            world.begin_looks(Moment::now(SystemTime::now()));
                        }
                        let now = Moment::now(SystemTime::now());
                        assert_eq!(world.since(&question, now, true), Since::Same, "{question:?}");
                        world.moved();
                    };
                    let before = SystemTime::now();
                    look();
                    fs::write(dir.join("two"), "2").unwrap();
                    let ended = if is_known { SystemTime::now() } else { before };
                    std::thread::sleep(2 * TICK);
                    look();
                    let what = format!("{question:?}, known: {is_known}, looks kept: {is_kept}");
                    let expected = (is_listed && !is_known).then_some(dir);
                    assert_eq!(world.found_another(|_, then| ended > then), expected, "{what}");
                }
            }
        }
        // An answer about a directory into which an output is put back next is another one by then, and no other one is.
        for (question, is_other) in [(dir, true), (Question::Dir("beside".to_owned()), false)] {
            fs::create_dir_all(root.join("beside")).unwrap();
            std::thread::sleep(2 * TICK);
            let world = World::new(&root);
            world.keep_all();
            world.answer(&question);
            assert!(world.foresee(&root.join("dir/out"), "unit", vec![]));
            assert_eq!(world.found_another(|_, _| false).is_some(), is_other, "{question:?}");
        }
        fs::remove_dir_all(&root).unwrap();
    }

    /// A question asks about the output where its path is the output's, however it is written, or lies above or below it.
    #[test]
    fn an_output_that_is_put_ends_what_was_found_at_its_path_above_it_and_below_it() {
        let root = std::env::temp_dir().join(format!("incremental-puts-{}", std::process::id()));
        fs::create_dir_all(root.join("out/a")).unwrap();
        let world = World::new(&root);
        world.share_looks();
        world.set_load("project", Answer::Absent);
        world.begin_looks(Moment::now(SystemTime::now()));
        let file = |path: &str| Question::File(path.to_owned());
        let dir = |path: &str| Question::Dir(path.to_owned());
        let gone = [
            file("out/a"),
            file("./out/a"),
            file("lib/../out/a"),
            file(&root.join("out/a").to_string_lossy()),
            file("out/a/in/it"),
            dir("out"),
            dir(""),
            Question::OthersIn("out".to_owned(), vec!["a".to_owned()]),
            Question::Tree("out/a".to_owned()),
            Question::Link("out".to_owned()),
        ];
        let stays = [file("out/ab"), file("out/a.b"), file("out/a-b/c"), file("outer"), file("lib/a"), dir("/usr")];
        let of_load = Question::Load("project".to_owned());
        let all = || gone.iter().chain(&stays).chain([&of_load]);
        all().for_each(|question| drop(world.answer(question)));
        let (before, was) = (world.looks_number().unwrap(), world.answered_again());
        assert_eq!(
            (world.has_put(), world.gone_since(before), world.put_since(before)),
            (false, Some(vec![]), Some(vec![]))
        );
        // The second time, what is found after the first put is known by its path too.
        for _ in 0..2 {
            let number = world.looks_number().unwrap();
            world.puts(&[root.join("out/a")]);
            assert!(world.has_put() && world.looks_number() != Some(number));
            let mut now: Vec<Question> = world.gone_since(number).unwrap();
            let mut want = gone.to_vec();
            now.sort();
            want.sort();
            assert_eq!(now, want);
            assert_eq!(world.put_since(number), Some(vec![root.join("out/a")]));
            all().for_each(|question| drop(world.answer(question)));
        }
        assert_eq!(world.answered_again() - was, 2 * (stays.len() + 1), "only what stays is not worked out anew");
        // The load is no look, and its new answer is one too.
        let number = world.looks_number().unwrap();
        world.set_load("project", Answer::Unknown);
        assert_eq!(world.gone_since(number), Some(vec![of_load.clone()]));
        // Only what the file system holds is compared at the end.
        assert_eq!(world.end_looks().len(), gone.len() + stays.len());
        assert_eq!((world.gone_since(number), world.put_since(number)), (None, None));
        fs::remove_dir_all(&root).unwrap();
    }

    #[test]
    fn a_clock_that_was_put_back_hides_no_edit() {
        let root = std::env::temp_dir().join(format!("incremental-clock-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("in"), "1").unwrap();
        let world = World::new(&root);
        let since = |moment| world.since(&Question::File("in".to_owned()), moment, false);
        // The clock said this when the moment began, and is an hour behind that now.
        let ahead = SystemTime::now() + Duration::from_secs(3600);
        let lost = since(Moment { time: ahead, system: ahead, clock: Instant::now() });
        std::thread::sleep(2 * TICK);
        let steady = since(Moment::now(SystemTime::now()));
        fs::remove_dir_all(&root).unwrap();
        assert_eq!((lost, steady), (Since::CannotTell, Since::Same));
    }

    /// The kernel takes no name as long as this one, and does not follow a link that leads to itself. So the engine did not look,
    /// and that is another thing than that nothing is there.
    #[test]
    fn a_look_that_gave_no_answer_is_none() {
        let root = std::env::temp_dir().join(format!("incremental-lost-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        std::os::unix::fs::symlink("loop", root.join("loop")).unwrap();
        let (world, long) = (World::new(&root), "x".repeat(300));
        for (name, no_answer) in [("none", false), (&long, true)] {
            let at = root.join(name);
            for question in [Question::OnPath(name.to_owned()), Question::Program(name.to_owned())] {
                let is = if no_answer { Answer::Unknown } else { Answer::Absent };
                assert_eq!(world.answer(&question), Some(is), "{name}");
            }
            for follow in [false, true] {
                let look = look_at(&at, follow).0;
                assert_eq!(is_same(&look, &look, false), !no_answer, "{name}, {follow}");
            }
            assert_eq!(can_be_dir(&at), no_answer, "{name}");
            assert_eq!(world.is_new(&at, false, Moment::now(SystemTime::now())), no_answer, "{name}");
        }
        let made_up = ["loop", ".", "/proc/self/stat"].map(|name| can_be_made_up(&root.join(name)));
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(made_up, [true, false, true]);
    }

    #[test]
    fn a_moment_taken_back_sees_an_edit_since_then_and_not_one_before() {
        let root = std::env::temp_dir().join(format!("incremental-back-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("old"), "1").unwrap();
        fs::write(root.join("in"), "1").unwrap();
        std::thread::sleep(2 * TICK);
        let (then, system_then) = (Instant::now(), SystemTime::now());
        std::thread::sleep(2 * TICK);
        fs::write(root.join("in"), "2").unwrap();
        std::thread::sleep(2 * TICK);
        let world = World::new(&root);
        let since = |path: &str, moment| world.since(&Question::File(path.to_owned()), moment, false);
        let (now, back) = (Moment::now(SystemTime::now()), Moment::now(SystemTime::now()).back_to(then, system_then));
        let seen = [since("in", now), since("in", back), since("old", back)];
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(seen, [Since::Same, Since::Changed, Since::Same]);
    }

    #[test]
    fn a_moment_taken_back_keeps_an_edit_since_then_where_the_system_clock_went_forward() {
        let (then, system_then) = (Instant::now(), SystemTime::now());
        std::thread::sleep(TICK);
        // The system clock was put forward by an hour since then, or the machine slept for an hour, which the steady clock
        // does not count.
        let ahead = SystemTime::now() + Duration::from_secs(3600);
        let back = Moment { time: ahead, system: ahead, clock: Instant::now() }.back_to(then, system_then);
        assert!(back.time < system_then, "an edit after then has an earlier time than the moment taken back");
    }

    /// Whether something is there and what it is stays the same where only its content changed. Where it was put there, by
    /// another name for what is there now, nobody knows what was there before.
    #[test]
    fn what_a_place_holds_is_another_thing_only_where_something_was_put_there() {
        let root = std::env::temp_dir().join(format!("incremental-world-link-{}", std::process::id()));
        fs::create_dir_all(root.join("d/sub")).unwrap();
        fs::write(root.join("d/file"), "a").unwrap();
        std::thread::sleep(TICK * 3);
        let moment = Moment::now(SystemTime::now());
        std::thread::sleep(TICK * 3);
        let since = |path: &str| World::new(&root).since(&Question::Link(path.to_owned()), moment, false);
        fs::write(root.join("d/sub/new"), "").unwrap();
        fs::write(root.join("d/file"), "b").unwrap();
        assert_eq!([since("d/sub"), since("d/file")], [Since::Same, Since::Same]);
        fs::write(root.join("other"), "c").unwrap();
        fs::rename(root.join("other"), root.join("d/file")).unwrap();
        assert_eq!(since("d/file"), Since::CannotTell);
        fs::create_dir(root.join("another")).unwrap();
        fs::rename(root.join("d/sub"), root.join("gone")).unwrap();
        fs::rename(root.join("another"), root.join("d/sub")).unwrap();
        assert_ne!(since("d/sub"), Since::Same);
        fs::remove_dir_all(root).unwrap();
    }

    /// Whether this is the test `name` in a process with mounts of its own. Where it is not, it runs the test in one, and says where
    /// that could not be.
    fn has_its_own_mounts(name: &str) -> bool {
        const INSIDE: &str = "ENGINE_TEST_HAS_ITS_OWN_MOUNTS";
        if std::env::var_os(INSIDE).is_some() {
            return true;
        }
        // With no change of how mounts go between the namespaces, which a container can refuse; none of its own goes out.
        let mut alone = std::process::Command::new("unshare");
        alone.args(["-Urm", "--propagation", "unchanged"]).arg(std::env::current_exe().unwrap());
        let Ok(done) = alone.args(["--exact", name, "--nocapture"]).env(INSIDE, "yes").output() else {
            println!("UNKNOWN: no test with an overlay here: there is no unshare");
            return false;
        };
        let said = String::from_utf8_lossy(&done.stdout).into_owned() + &String::from_utf8_lossy(&done.stderr);
        match said.lines().find(|line| line.starts_with("UNKNOWN: ") || line.starts_with("unshare: ")) {
            Some(why) => println!("UNKNOWN: no test with an overlay here: {why}"),
            None => assert!(done.status.success() && said.contains("1 passed"), "{said}"),
        }
        false
    }

    fn mount(kind: &std::ffi::CStr, at: &Path, options: &str) -> std::result::Result<(), String> {
        let (at, options) = (CString::new(at.as_os_str().as_bytes()).unwrap(), CString::new(options).unwrap());
        // SAFETY: each pointer is to a text that ends with a zero and lives until the call returns.
        let done = unsafe { libc::mount(c"none".as_ptr(), at.as_ptr(), kind.as_ptr(), 0, options.as_ptr().cast()) };
        (done == 0).then_some(()).ok_or_else(|| format!("UNKNOWN: {kind:?}: {}", io::Error::last_os_error()))
    }

    /// What somebody does to an overlay, whose top directory it is given.
    type Does = fn(&Path);

    /// An overlay at `at/all`, on a file system in memory at `at`. In the layer below are `top/d/e/f` and `top/d/file`. Through the
    /// overlay come `top/d/before`, which puts `top` and `d` into the layer on top too, and `top/m/file`, which is only there. What
    /// changes after it gets a time of a later tick.
    fn overlay(at: &Path) -> std::result::Result<PathBuf, String> {
        fs::create_dir_all(at).unwrap();
        mount(c"tmpfs", at, "")?;
        ["low/top/d/e", "up", "work", "all"].iter().for_each(|dir| fs::create_dir_all(at.join(dir)).unwrap());
        ["low/top/d/e/f", "low/top/d/file"].iter().for_each(|file| fs::write(at.join(file), file).unwrap());
        let all = at.join("all");
        mount(c"overlay", &all, &format!("lowerdir={0}/low,upperdir={0}/up,workdir={0}/work,userxattr", at.display()))?;
        fs::write(all.join("top/d/before"), "").unwrap();
        fs::create_dir(all.join("top/m")).unwrap();
        fs::write(all.join("top/m/file"), "").unwrap();
        std::thread::sleep(TICK * 3);
        Ok(all)
    }

    fn unmount(at: &Path) {
        for at in [at.join("all"), at.to_owned()] {
            let at = CString::new(at.as_os_str().as_bytes()).unwrap();
            // SAFETY: the text ends with a zero and lives until the call returns.
            assert_eq!(unsafe { libc::umount2(at.as_ptr(), libc::MNT_DETACH) }, 0, "{}", io::Error::last_os_error());
        }
    }

    /// The number and the two times of what is at a path.
    fn times(at: &Path) -> (u64, (i64, i64), (i64, i64)) {
        let there = fs::metadata(at).unwrap();
        (there.ino(), (there.mtime(), there.mtime_nsec()), (there.ctime(), there.ctime_nsec()))
    }

    /// On an overlay the first write below a directory from below copies an entry of it into the layer on top and puts back the
    /// directory's time of the last write (`ovl_do_copy_up` in `fs/overlayfs/copy_up.c`), so only its time of a change moves, as
    /// after a new name. A path through it led to the same place where the directory above did not change, which a new name changes
    /// too. Nobody can tell where that changed as well, nor where nothing in the directory is new.
    #[test]
    fn a_directory_of_an_overlay_that_got_a_first_write_below_it_from_below_led_to_the_same_place() {
        if !has_its_own_mounts(
            "world::tests::a_directory_of_an_overlay_that_got_a_first_write_below_it_from_below_led_to_the_same_place",
        ) {
            return;
        }
        let root = std::env::temp_dir().join(format!("incremental-overlay-way-{}", std::process::id()));
        let writes: Does = |top| fs::write(top.join("d/e/x"), "").unwrap();
        let beside: Does = |top| fs::create_dir(top.join("new")).unwrap();
        let rights: Does = |top| fs::set_permissions(top.join("d"), fs::Permissions::from_mode(0o700)).unwrap();
        let away: Does = |top| {
            fs::rename(top.join("m"), top.join("n")).and_then(|()| fs::rename(top.join("n"), top.join("m"))).unwrap()
        };
        // What happens after the moment, the directory on the way to its `file`, and what is said of that.
        let cases: [(&str, &[Does], &str, Since); 4] = [
            ("the first write below it from below", &[writes], "d", Since::Same),
            ("that, and a new name beside it", &[writes, beside], "d", Since::Changed),
            ("other rights", &[rights], "d", Since::Changed),
            ("a new name, and the old one back", &[away], "m", Since::Changed),
        ];
        let mut wrong = Vec::new();
        for (number, (what, does, dir, is)) in cases.into_iter().enumerate() {
            let at = root.join(number.to_string());
            let all = match overlay(&at) {
                Ok(all) => all,
                Err(why) => return println!("{why}"),
            };
            let moment = Moment::now(SystemTime::now());
            std::thread::sleep(TICK * 3);
            let was = times(&all.join("top").join(dir));
            does.iter().for_each(|does| does(&all.join("top")));
            let now = times(&all.join("top").join(dir));
            assert!((now.0, now.1) == (was.0, was.1) && now.2 != was.2, "{what}: so this shows nothing");
            let since = World::new(&root).since(&Question::File(format!("{number}/all/top/{dir}/file")), moment, false);
            if since != is {
                wrong.push(format!("{what}: {since:?}"));
            }
            unmount(&at);
        }
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(wrong, Vec::<String>::new());
    }

    /// [`World::is_but_for_own`] for a tree on an overlay in which the unit wrote below a directory from below. That gives the
    /// directory above only a new time of a change, as a new name does, and that is no change where nothing changed the directory
    /// above that, which a new name changes too. The new entry is looked at itself, and there a stranger's first write is seen.
    #[test]
    fn a_tree_of_an_overlay_in_which_the_unit_wrote_from_below_is_as_it_was_but_for_its_own() {
        if !has_its_own_mounts(
            "world::tests::a_tree_of_an_overlay_in_which_the_unit_wrote_from_below_is_as_it_was_but_for_its_own",
        ) {
            return;
        }
        let root = std::env::temp_dir().join(format!("incremental-overlay-tree-{}", std::process::id()));
        let writes: Does = |top| fs::write(top.join("d/e/x"), "").unwrap();
        let makes: Does = |top| fs::create_dir(top.join("new")).unwrap();
        let elsewhere: Does = |top| fs::write(top.join("m/own"), "").unwrap();
        // Opens the file for writing and writes nothing, which copies it into the layer on top all the same.
        let opens: Does = |top| drop(File::options().write(true).open(top.join("d/e/f")).unwrap());
        let rights: Does = |top| fs::set_permissions(top.join("d"), fs::Permissions::from_mode(0o700)).unwrap();
        // What happens after the moment, what of that is the unit's own, and whether all else is as it was.
        let cases: [(&str, &[Does], &[&str], bool); 4] = [
            ("the unit's first write below it from below", &[writes], &["d/e/x"], true),
            ("that, and a directory that the unit made beside it", &[writes, makes], &["d/e/x", "new/"], false),
            ("a stranger's first write below it from below", &[elsewhere, opens], &["m/own"], false),
            ("other rights", &[elsewhere, rights], &["m/own"], false),
        ];
        let mut wrong = Vec::new();
        for (number, (what, does, own, is)) in cases.into_iter().enumerate() {
            let at = root.join(number.to_string());
            let all = match overlay(&at) {
                Ok(all) => all,
                Err(why) => return println!("{why}"),
            };
            let question = Question::Tree(format!("{number}/all/top"));
            let Some(Answer::Found(content)) = World::new(&root).answer(&question) else {
                panic!("{what}: no content")
            };
            let moment = Moment::now(SystemTime::now());
            std::thread::sleep(TICK * 3);
            let was = times(&all.join("top/d"));
            does.iter().for_each(|does| does(&all.join("top")));
            assert_ne!(times(&all.join("top/d")).2, was.2, "{what}: so this shows nothing");
            // What changed later than a tick before the unit's end was somebody else.
            std::thread::sleep(TICK * 3);
            let ended = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos() as u64;
            let changed = own.iter().map(|path| format!("{number}/all/top/{path}")).collect();
            let own = Own { changed, lists: Some(Vec::new()), ended: Some(ended), ..Own::default() };
            if World::new(&root).is_but_for_own(&question, &content, moment, &own) != is {
                wrong.push(what);
            }
            unmount(&at);
        }
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(wrong, Vec::<&str>::new());
    }

    #[test]
    fn a_fact_of_the_machine_that_is_another_one_than_at_first_has_changed() {
        let (world, moment) = (World::new("/"), Moment::now(SystemTime::now()));
        let question = Question::Host("identity".to_owned());
        let since = || world.since(&question, moment, false);
        assert!(world.answer(&question).is_some());
        assert_eq!(since(), Since::Same);
        world.hosts.borrow_mut().insert("identity".to_owned(), Answer::Found("somebody else".to_owned()));
        assert_eq!(since(), Since::Changed);
    }

    /// Else a result that rests on where the first one is would hold in the second.
    #[test]
    fn two_checkouts_whose_paths_are_no_text_stay_two() {
        let at = |bytes: &[u8]| OsString::from_vec(bytes.to_vec());
        let world = |root: &[u8], word: &[u8]| World::new(at(root)).starting(None, vec![at(b"plug-in"), at(word)]);
        let (one, other) = (world(b"/p-\xfe", b"--in=/p-\xfe/a"), world(b"/p-\xff", b"--in=/p-\xfe/a"));
        let place = Question::Place(crate::place::ROOT.to_owned());
        assert_ne!(one.answer(&place), other.answer(&place));
        let names = |world: &World| world.in_values([&Question::Arguments(())]).into_iter().collect::<Vec<_>>();
        assert_eq!((names(&one), names(&other)), (vec![crate::place::ROOT.to_owned()], vec![]));
        assert_eq!(names(&world(b"/p", b"/p/\xff")), [crate::place::ROOT], "a word that is no text names it too");
        assert_eq!(world(b"/p", b"").answer(&place), Some(Answer::Found("/p".to_owned())));
    }

    #[test]
    fn two_mounts_whose_names_are_no_text_stay_two() {
        assert_ne!(letters(b"/a\xfe rw"), letters(b"/a\xff rw"));
        assert_eq!(letters(b"/a rw"), "/a rw");
    }

    /// The kernel is asked again as soon as anything is another one on which its last "yes" rests. The one that is remembered
    /// here is wrong, since nobody may run the file, root neither. So the answer says from whom it is.
    #[test]
    fn a_right_holds_only_for_the_same_file_and_user_and_mounts() {
        let root = std::env::temp_dir().join(format!("incremental-right-{}", std::process::id()));
        let at = root.join("in");
        let mode = |bits: u32| fs::set_permissions(&at, fs::Permissions::from_mode(bits)).unwrap();
        // An access list in which one more user may read the file.
        let list = || {
            let entry = |tag: u16, may: u16, who: u32| {
                [&tag.to_le_bytes()[..], &may.to_le_bytes(), &who.to_le_bytes()].concat()
            };
            let none = u32::MAX;
            let all =
                [entry(1, 6, none), entry(2, 4, 65534), entry(4, 4, none), entry(16, 4, none), entry(32, 4, none)];
            let all = [2u32.to_le_bytes().to_vec(), all.concat()].concat();
            let path = std::ffi::CString::new(at.as_os_str().as_bytes()).unwrap();
            let name = c"system.posix_acl_access".as_ptr();
            let done = unsafe { libc::setxattr(path.as_ptr(), name, all.as_ptr().cast(), all.len(), 0) };
            assert_eq!(done, 0, "UNKNOWN: this file system has no access lists: {}", io::Error::last_os_error());
        };
        let another_file = || {
            fs::write(root.join("new"), "1").unwrap();
            fs::rename(root.join("new"), &at).unwrap();
        };
        let written = || fs::write(&at, "2").unwrap();
        let nothing = || ();
        let mine = whose_rights().unwrap();
        type Row<'a> = (&'a str, &'a dyn Fn(), &'a str, u8, bool, bool);
        // What changes after the answer, for whom that was, which right it was, whether looks are kept, and who must answer.
        let table: [Row; 9] = [
            ("nothing", &nothing, &mine, 4, true, true),
            ("another user, or another mount", &nothing, "another", 4, true, false),
            ("nobody knows for whom it was", &nothing, "", 4, true, false),
            ("it was about other rights", &nothing, &mine, 3, true, false),
            ("a unit may write meanwhile", &nothing, &mine, 4, false, false),
            ("another mode", &|| mode(0o600), &mine, 4, true, false),
            ("another access list", &list, &mine, 4, true, false),
            ("another content", &written, &mine, 4, true, false),
            ("another file", &another_file, &mine, 4, true, false),
        ];
        let mut wrong = Vec::new();
        for (what, change, whose, may, keeps_looks, is_remembered) in table {
            let _ = fs::remove_dir_all(&root);
            fs::create_dir_all(&root).unwrap();
            fs::write(&at, "1").unwrap();
            mode(0o644);
            let known = Known { stamp: Stamp::of(&fs::metadata(&at).unwrap()), content: None, may, links: 0 };
            std::thread::sleep(2 * TICK);
            change();
            let world = World::new(&root);
            world.remember(Stamps {
                files: HashMap::from([(at.clone(), known)]),
                whose: whose.to_owned(),
                ..Stamps::default()
            });
            if keeps_looks {
                world.share_looks();
                world.begin_looks(Moment::now(SystemTime::now()));
            }
            let answer = world.answer(&Question::May("in".to_owned(), "run".to_owned()));
            let is_yes = answer == Some(Answer::Found("yes".to_owned()));
            if is_yes != is_remembered || !is_yes && answer != Some(Answer::Found("no".to_owned())) {
                wrong.push(format!("{what}: {answer:?}"));
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// The times of a file say nothing of its rights: somebody who writes to it moves them, and leaves the right. So where they
    /// moved since the moment, the right is looked at once more, and it is the same only where the kernel gives the answer
    /// of the look again and the times show no other mode, owner or access list since the moment. A right that is gone is
    /// never the same. Each row starts from a file that anybody may run; root may run it too.
    #[test]
    fn a_right_is_the_same_where_only_the_content_changed_since() {
        let root = std::env::temp_dir().join(format!("incremental-right-since-{}", std::process::id()));
        let at = root.join("log");
        let question = Question::May("log".to_owned(), "run".to_owned());
        let mode = |bits: u32| fs::set_permissions(&at, fs::Permissions::from_mode(bits)).unwrap();
        let appended = || {
            let mut file = File::options().append(true).open(&at).unwrap();
            io::Write::write_all(&mut file, b"more\n").unwrap();
        };
        let replaced = || {
            fs::write(root.join("new"), "1").unwrap();
            fs::set_permissions(root.join("new"), fs::Permissions::from_mode(0o644)).unwrap();
            fs::rename(root.join("new"), &at).unwrap();
        };
        let nothing = || ();
        type Row<'a> = (&'a str, &'a dyn Fn(), Since, Since);
        // What changes after the look, what the times say of that, and what the right says.
        let table: [Row; 6] = [
            ("nothing", &nothing, Since::Same, Since::Same),
            ("written to", &appended, Since::Changed, Since::Same),
            (
                "written to twice",
                &|| {
                    appended();
                    appended();
                },
                Since::Changed,
                Since::Same,
            ),
            ("the right gone", &|| mode(0o644), Since::Changed, Since::Changed),
            ("another mode, and the same right", &|| mode(0o750), Since::Changed, Since::Changed),
            ("another file that may not be run", &replaced, Since::Changed, Since::Changed),
        ];
        let mut wrong = Vec::new();
        for (what, change, by_times, by_right) in table {
            let _ = fs::remove_dir_all(&root);
            fs::create_dir_all(&root).unwrap();
            fs::write(&at, "1\n").unwrap();
            mode(0o755);
            std::thread::sleep(2 * TICK);
            let moment = Moment::now(SystemTime::now());
            let world = World::new(&root);
            let then = world.answer(&question).unwrap();
            std::thread::sleep(2 * TICK);
            change();
            let seen = (world.since(&question, moment, false), world.right_since(&question, &then, moment));
            if seen != (by_times, by_right) || then != Answer::Found("yes".to_owned()) {
                wrong.push(format!("{what}: {then:?} {seen:?}"));
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// What an engine learns while it runs comes to what the store knew, and goes before it where both know a file.
    #[test]
    fn what_is_learned_is_beside_what_the_store_knew() {
        let world = World::new("nowhere");
        let stamp = Stamp::of(&fs::metadata("/").unwrap());
        let files = |all: &[(&str, u8)]| {
            let known = |(path, may): &(&str, u8)| (path.into(), Known { stamp, content: None, may: *may, links: 0 });
            all.iter().map(known).collect()
        };
        world.remember(Stamps {
            files: files(&[("old", 1), ("both", 1)]),
            whose: "mine".to_owned(),
            ..Stamps::default()
        });
        world.learn(Stamps { files: files(&[("both", 2), ("new", 2)]), ..Stamps::default() });
        let seen = world.seen();
        let mut all: Vec<(&Path, u8)> = seen.files.iter().map(|(path, known)| (path.as_path(), known.may)).collect();
        all.sort_unstable();
        assert_eq!(all, [("both", 2), ("new", 2), ("old", 1)].map(|(path, may)| (Path::new(path), may)));
        assert_eq!(seen.whose, "mine");
    }

    /// To follow a path, it is looked at as itself, and where that finds no link the same look serves the answer about it. It
    /// serves no longer than any other look: not after something was written there, and not whoever needs a later one.
    #[test]
    fn the_look_that_followed_a_path_serves_no_longer_than_another_one() {
        type Then = fn(&World, &Path, &Question, SystemTime) -> Option<Answer>;
        let root = std::env::temp_dir().join(format!("incremental-followed-{}", std::process::id()));
        let (at, asked) = (root.join("in"), Question::File("in".to_owned()));
        // Which look serves after the file was written anew.
        let table: [(&str, bool, Then); 4] = [
            ("nobody says that it was", false, |world, _, asked, _| world.answer(asked)),
            ("the engine put it there", true, |world, at, asked, _| {
                world.puts(&[at.to_owned()]);
                world.answer(asked)
            }),
            ("a unit ended", true, |world, _, asked, _| {
                world.moved();
                world.begin_looks(Moment::now(SystemTime::now()));
                world.answer(asked)
            }),
            ("a later look is needed", true, |world, _, asked, time| {
                world.anew_since(Some(time), || world.answer(asked))
            }),
        ];
        let mut wrong = Vec::new();
        for (what, is_new, then) in table {
            let _ = fs::remove_dir_all(&root);
            fs::create_dir_all(&root).unwrap();
            fs::write(&at, "1").unwrap();
            std::thread::sleep(2 * TICK);
            let before = World::new(&root);
            let old = before.answer(&asked);
            let world = World::new(&root);
            world.remember(before.seen.take());
            world.share_looks();
            world.begin_looks(Moment::now(SystemTime::now()));
            assert!(Ways::new(&world).of(&asked).is_some());
            std::thread::sleep(2 * TICK);
            let time = SystemTime::now();
            fs::write(&at, "2").unwrap();
            let new = World::new(&root).answer(&asked);
            assert_ne!(old, new);
            if then(&world, &at, &asked, time) != if is_new { new } else { old } {
                wrong.push(what);
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "another look served where {wrong:?}");
    }

    /// Who looks, reads and looks again gets a later time each time, also where the clock is put back a little meanwhile.
    #[test]
    fn a_clock_that_is_put_back_a_little_changes_no_order() {
        let world = World::new(std::env::temp_dir());
        for ahead in [Duration::ZERO, TICK / 2, TICK] {
            let last = SystemTime::now() + ahead;
            world.last_time.set(last);
            let times = [(); 3].map(|()| world.now());
            assert!(
                last < times[0] && times[0] < times[1] && times[1] < times[2],
                "{ahead:?} ahead: {last:?}, {times:?}"
            );
        }
        world.last_time.set(SystemTime::now() + Duration::from_secs(3600));
        assert!(world.now() <= SystemTime::now(), "a clock that was an hour ahead goes on being so");
    }

    /// What somebody does between the look that is kept and the answer, or right after the answer, shows in a look from after it.
    /// Only what surely is another thing counts as changed, since a unit starts for that: another name beside a file that is not there
    /// is none. What came, was read and went is one, though its time alone does not tell. The answer is to a path by a link, since that
    /// to a path that was looked at comes from that look.
    #[test]
    fn what_changed_between_a_look_and_the_answer_counts_and_what_nobody_can_tell_starts_nothing() {
        type Do = fn(&Path);
        let (nothing, more, comes, goes): (Do, Do, Do, Do) = (
            |_| {},
            |root| fs::write(root.join("dir/more"), "1").unwrap(),
            |root| fs::write(root.join("dir/none"), "1").unwrap(),
            |root| fs::remove_file(root.join("dir/none")).unwrap(),
        );
        let edit: Do = |root| fs::write(root.join("dir/in"), "2").unwrap();
        let (dir, others) = ("dir".to_owned(), vec!["more".to_owned()]);
        let file = |path: &str| Question::File(path.to_owned());
        let by_link = file("link/none");
        let early: Do = |root| fs::write(root.join("dir/early"), "1").unwrap();
        let table: [(&str, Question, Do, Do, Do, Since); 8] = [
            ("nothing", file("dir/in"), nothing, nothing, nothing, Since::Same),
            ("another name beside a file that is there", file("dir/in"), nothing, more, nothing, Since::Same),
            ("another name beside one that is not", file("dir/none"), nothing, more, nothing, Since::CannotTell),
            ("a name that is left out", Question::OthersIn(dir, others), nothing, more, nothing, Since::CannotTell),
            ("another content", file("dir/in"), nothing, edit, nothing, Since::Changed),
            ("a file that came", by_link.clone(), nothing, comes, nothing, Since::Changed),
            ("a file that came, was read and went", by_link.clone(), nothing, comes, goes, Since::Changed),
            ("the same after another name came", by_link.clone(), early, comes, goes, Since::Changed),
        ];
        let root = std::env::temp_dir().join(format!("incremental-between-{}", std::process::id()));
        let mut wrong = Vec::new();
        for (what, question, first, before, after, is) in table {
            let _ = fs::remove_dir_all(&root);
            fs::create_dir_all(root.join("dir")).unwrap();
            fs::write(root.join("dir/in"), "1").unwrap();
            std::os::unix::fs::symlink("dir", root.join("link")).unwrap();
            std::thread::sleep(6 * TICK);
            let world = World::new(&root);
            world.share_looks();
            let moment = world.begin_looks(Moment::now(SystemTime::now()));
            // The clock of the file system can be behind that moment.
            std::thread::sleep(2 * TICK);
            first(&root);
            let looked = if question == by_link { file("dir/none") } else { question.clone() };
            let is_first = if root.join("dir/early").exists() { Since::CannotTell } else { Since::Same };
            assert_eq!(world.since(&looked, moment, false), is_first, "UNKNOWN: {what}: before the read");
            std::thread::sleep(2 * TICK);
            before(&root);
            std::thread::sleep(2 * TICK);
            world.answer(&question).unwrap();
            after(&root);
            // The second time it comes from what is kept.
            let says = [(); 2].map(|()| world.since(&question, moment, false));
            if says != [is; 2] {
                wrong.push(format!("{what}: {says:?}, not {is:?}"));
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// One request asks for many units, and what is kept of each answer rests on looks from after the request. One such look serves
    /// all of them, and no longer than any other look: not after something was written there, and not whoever needs a later one.
    #[test]
    fn a_look_taken_anew_serves_all_who_need_one_from_the_same_time_on() {
        type Then = fn(&World, &Path, SystemTime) -> SystemTime;
        let root = std::env::temp_dir().join(format!("incremental-anew-{}", std::process::id()));
        let (at, asked) = (root.join("dir/in"), Question::File("dir/in".to_owned()));
        // What happens after the file was written once more, and the time from which on a look is needed then.
        let table: [(&str, bool, Then); 4] = [
            ("nobody says that it was", false, |_, _, time| time),
            ("the engine put it there", true, |world, at, time| {
                world.puts(&[at.to_owned()]);
                time
            }),
            ("a unit ended", true, |world, _, time| {
                world.moved();
                world.begin_looks(Moment::now(SystemTime::now()));
                time
            }),
            ("a later look is needed", true, |_, _, _| SystemTime::now()),
        ];
        let mut wrong = Vec::new();
        for (what, is_new, then) in table {
            let _ = fs::remove_dir_all(&root);
            fs::create_dir_all(root.join("dir")).unwrap();
            fs::write(&at, "1").unwrap();
            std::thread::sleep(2 * TICK);
            let world = World::new(&root);
            world.share_looks();
            let moment = world.begin_looks(Moment::now(SystemTime::now()));
            assert_eq!(world.since(&asked, moment, false), Since::Same);
            std::thread::sleep(2 * TICK);
            let time = SystemTime::now();
            let is_from = |time| world.anew_since(Some(time), || world.since(&asked, moment, false));
            let before = world.looked_again();
            assert_eq!(is_from(time), Since::Same);
            let once = world.looked_again();
            assert!(once > before, "UNKNOWN: no look was taken anew");
            assert_eq!(is_from(time), Since::Same);
            assert_eq!(world.looked_again(), once, "the same looks were taken twice");
            fs::write(&at, "2").unwrap();
            std::thread::sleep(2 * TICK);
            let time = then(&world, &at, time);
            if (is_from(time) == Since::Changed) != is_new {
                wrong.push(what);
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "another look served where {wrong:?}");
    }

    /// A cache links its objects into several places, and nobody may write them. A link that is made elsewhere changes no file
    /// ([`Stamp::may_hold`]), by whatever path the file is read, where the bytes that were read there are known: as where the file
    /// was read while nobody could write it, or the store kept it. Another object in the place of a file is another file, also
    /// where this process saw both objects before and knows the bytes of both.
    #[test]
    fn another_object_of_a_cache_in_the_place_of_a_file_is_another_file() {
        let root = std::env::temp_dir().join(format!("incremental-objects-{}", std::process::id()));
        let file = |path: &str| Question::File(path.to_owned());
        let tree = |path: &str| Question::Tree(path.to_owned());
        let asked = [file("dir/in"), file("link/in"), file("link/../dir/in"), tree("dir"), tree("link")];
        let mut wrong = Vec::new();
        for (question, is_kept) in asked.iter().flat_map(|question| [false, true].map(|is_kept| (question, is_kept))) {
            let _ = fs::remove_dir_all(&root);
            for dir in ["cache", "dir"] {
                fs::create_dir_all(root.join(dir)).unwrap();
            }
            std::os::unix::fs::symlink("dir", root.join("link")).unwrap();
            for (text, at) in [("1", "dir/in"), ("2", "other")] {
                let object = root.join("cache").join(text);
                fs::write(&object, text).unwrap();
                fs::set_permissions(&object, fs::Permissions::from_mode(0o444)).unwrap();
                fs::hard_link(&object, root.join(at)).unwrap();
            }
            let world = World::new(&root);
            let (one, two) = (world.answer(question), world.answer(&file("other")));
            // A file that was written a moment ago can still be in a write, so a read of it gives no bytes that hold
            // ([`holds`]). Here they are noted as the store notes those of a file that it kept.
            let objects = [("dir/in", "1"), ("link/in", "1"), ("link/../dir/in", "1"), ("other", "2")];
            for (path, object) in objects {
                let object = root.join("cache").join(object);
                let (there, digest) = (fs::metadata(&object).unwrap(), Object::File(&object).digest().unwrap());
                world.see_first(&world.place(path), &Stamp::of(&there), there.nlink(), Some(&digest));
            }
            std::thread::sleep(3 * TICK);
            if is_kept {
                world.share_looks();
            }
            let moment = world.begin_looks(Moment::now(SystemTime::now()));
            std::thread::sleep(3 * TICK);
            fs::hard_link(root.join("cache/1"), root.join("elsewhere")).unwrap();
            if world.since(question, moment, true) != Since::Same {
                wrong.push(format!("{question:?}, looks kept: {is_kept}: a link that was made elsewhere"));
            }
            fs::hard_link(root.join("cache/2"), root.join("next")).unwrap();
            fs::rename(root.join("next"), root.join("dir/in")).unwrap();
            let now = world.answer(question);
            assert!(now != one && two.is_some(), "UNKNOWN: the answer is from before the write");
            if world.since(question, moment, true) != Since::Changed {
                wrong.push(format!("{question:?}, looks kept: {is_kept}: another object"));
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// The clock was an hour ahead when the looks began and was put right since. The moment that is asked about is from before the
    /// clock went ahead, so it is not lost, and the looks are.
    #[test]
    fn a_look_from_before_the_clock_was_put_back_vouches_for_no_answer() {
        let root = std::env::temp_dir().join(format!("incremental-ahead-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("in"), "1").unwrap();
        let file = Question::File("in".to_owned());
        std::thread::sleep(3 * TICK);
        let before = Moment::now(SystemTime::now());
        let world = World::new(&root);
        world.share_looks();
        let ahead = SystemTime::now() + Duration::from_secs(3600);
        world.begin_looks(Moment { time: ahead, system: ahead, clock: Instant::now() });
        assert_eq!(world.since(&file, before, true), Since::Same, "UNKNOWN: it changed before the write");
        std::thread::sleep(3 * TICK);
        fs::write(root.join("in"), "2").unwrap();
        let answer = world.answer(&file);
        let since = world.since(&file, before, true);
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(answer, Some(Answer::Found(digest(b"2"))), "UNKNOWN: the answer is from before the write");
        assert_ne!(since, Since::Same);
    }

    /// The way of a directory is worked out once for all who ask, and serves no longer than the looks it was worked out from: not
    /// after something was put on it, also where the path that is asked about leads there by a link and does not name it, and
    /// not whoever needs a later look.
    #[test]
    fn the_way_of_a_directory_serves_no_longer_than_the_looks_do() {
        type Then = fn(&World, &Path, SystemTime, &mut dyn FnMut());
        let root = std::env::temp_dir().join(format!("incremental-way-of-{}", std::process::id()));
        let table: [(&str, bool, Then); 4] = [
            ("nobody says that it changed", false, |_, _, _, ask| ask()),
            ("the engine put it there", true, |world, at, _, ask| {
                world.puts(&[at.to_owned()]);
                ask();
            }),
            ("a unit ended", true, |world, _, _, ask| {
                world.moved();
                world.begin_looks(Moment::now(SystemTime::now()));
                ask();
            }),
            ("a later look is needed", true, |world, _, time, ask| world.anew_since(Some(time), ask)),
        ];
        let mut wrong = Vec::new();
        for asked in ["dir/in", "link/in"].map(|path| Question::File(path.to_owned())) {
            for (what, is_new, then) in table {
                let _ = fs::remove_dir_all(&root);
                fs::create_dir_all(root.join("dir")).unwrap();
                fs::create_dir_all(root.join("other")).unwrap();
                std::os::unix::fs::symlink("dir", root.join("link")).unwrap();
                let world = World::new(&root);
                world.share_looks();
                world.begin_looks(Moment::now(SystemTime::now()));
                let old = Ways::new(&world).of(&asked);
                let dirs = world.dirs_followed();
                assert!(old == Ways::new(&world).of(&asked) && world.dirs_followed() == dirs, "worked out twice");
                std::thread::sleep(2 * TICK);
                let time = SystemTime::now();
                fs::remove_dir(root.join("dir")).unwrap();
                std::os::unix::fs::symlink("other", root.join("dir")).unwrap();
                let new = Ways::new(&World::new(&root)).of(&asked);
                assert_ne!(old, new);
                let mut now = None;
                then(&world, &root.join("dir"), time, &mut || now = Ways::new(&world).of(&asked));
                if now != if is_new { new } else { old } {
                    wrong.push(format!("{asked:?}: {what}"));
                }
            }
        }
        fs::remove_dir_all(&root).unwrap();
        assert!(wrong.is_empty(), "another way served where {wrong:#?}");
    }

    /// What the kernel said is asked once for as long as nothing changes, and only a "yes" is remembered.
    #[test]
    fn a_yes_of_the_kernel_is_remembered_with_the_stamp() {
        let root = std::env::temp_dir().join(format!("incremental-yes-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        fs::write(root.join("in"), "1").unwrap();
        fs::write(root.join("late"), "1").unwrap();
        std::thread::sleep(2 * TICK);
        let late = root.join("late");
        let tried = (0..1000).find_map(|_| {
            fs::write(&late, "2").unwrap();
            let changed = Stamp::of(&fs::metadata(&late).unwrap());
            let world = World::new(&root);
            world.share_looks();
            world.begin_looks(Moment::now(SystemTime::now()));
            let ask = |path: &str, what: &str| world.answer(&Question::May(path.to_owned(), what.to_owned()));
            let yes = Some(Answer::Found("yes".to_owned()));
            assert_eq!([ask("late", "write"), ask("in", "write"), ask(".", "write")], [yes.clone(), yes.clone(), yes]);
            // The look can come so late that the next change has another time. Only where that is not so even now, it was not.
            let is_soon = !changed.read_for(&late, || ()).1;
            assert_eq!(ask("in", "run"), Some(Answer::Found("no".to_owned())));
            assert_eq!(ask("none", "write"), Some(Answer::Absent));
            let may = |path: &str| world.seen().files.get(&root.join(path)).map(|known| known.may);
            is_soon.then(|| [may("in"), may("late"), may("none")])
        });
        assert_eq!(tried, Some([Some(2), None, None]), "what changed just now can change again");
        fs::remove_dir_all(&root).unwrap();
    }

    /// Who may write to a file can change right after the kernel said yes. A look after that finds the new stamp, and the yes is not
    /// of it, however old it is by then.
    #[test]
    fn a_yes_of_the_kernel_is_not_kept_for_what_the_file_was_after_it() {
        let root = std::env::temp_dir().join(format!("incremental-yes-then-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        let at = root.join("in");
        fs::write(&at, "1").unwrap();
        std::thread::sleep(2 * TICK);
        let world = World::new(&root);
        world.share_looks();
        world.begin_looks(Moment::now(SystemTime::now()));
        let yes = Answer::Found("yes".to_owned());
        // A look is taken anew here, so none is kept from before the question.
        let is_kept = world.anew_since(Some(SystemTime::now() + 20 * TICK), || {
            let said = world.right_by(&at, "write", || {
                fs::set_permissions(&at, fs::Permissions::from_mode(0o444)).unwrap();
                std::thread::sleep(2 * TICK);
                yes.clone()
            });
            assert_eq!(said, yes);
            world.is_remembered(&at, "write")
        });
        fs::remove_dir_all(&root).unwrap();
        assert!(!is_kept, "the file may not be written to any more");
    }
}
