//! The files that other results of a unit left in the project, at places where the one that is put back has nothing.
//!
//! Such a file goes only where it is certain that nobody has it. A path alone does not say that: it can lead through a link or a
//! mount, and a file system can take two names for one. So each output that somebody has is compared by its place, which is
//! the directory by its number and the name in it. Where one of them can be the file by another way than by the file's own path,
//! nobody can tell whose it is. Then it stays, and a line says so. A number never makes a file go.
//!
//! Where a result had a whole directory, each file in it is one that it left. They go together with the directory, and only where all
//! that is in it is as the result had it and nobody's ([`Left::add_whole`]). Else all of it stays. A directory in which nothing is but
//! what was left counts as left too ([`Left::take_dirs`]).

use crate::foreseen::Entry;
use crate::message::Kept;
use crate::place::{Below, Places};
use crate::store::Store;
use crate::world::{self, Kind, World};
use std::cell::{LazyCell, RefCell};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::ffi::{OsStr, OsString};
use std::fs;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;

/// Device and inode.
pub type Number = (u64, u64);

/// Why a file stays of which only the place says that a result left it.
const NOT_KNOWN: &str =
    "nobody knows any more what the result had there, so it can be somebody's; delete it, or declare it as an input";

/// Why a file stays that lies in a directory which a result had as a whole, where there is no other reason: something else in it is no
/// leftover.
pub const IN_A_WHOLE: &str = "a unit has something in it now";

/// Whether nothing of a result that had these outputs lies where one that has those of `now` would leave none. Results of a unit
/// have their outputs in the same order: where that is not so, this says no.
pub fn leaves_nothing(had: &BTreeMap<String, Kept>, now: &BTreeMap<String, Kept>) -> bool {
    had.len() == now.len() && had.values().zip(now.values()).all(|(had, now)| is_same_place(had, now))
}

/// Whether this output of now is where that one was. A link that was there leads elsewhere, so there it has to be the same one.
pub fn is_same_place(had: &Kept, now: &Kept) -> bool {
    match (had, now) {
        (Kept::Path(was, content), Kept::Path(is, other)) => {
            was.place == is.place
                && was.path == is.path
                && (world::kind_of(content).0 != Kind::Link
                    || had == now
                    || world::is_any(content) && world::kind_of(other).0 == Kind::Link)
        }
        (Kept::Path(..), Kept::Text(_)) => false,
        (Kept::Text(_), _) => true,
    }
}

/// An output of a result, as [`is_same_place`] looks at it: the place and the path below it where it is at a path, and the content.
/// A record that was not read gives these from its file ([`crate::file::Shared::outputs_of`]) and needs nothing else.
pub type Written<'a> = (Option<(&'a str, &'a str)>, &'a str);

/// [`leaves_nothing`], of outputs as [`Written`] has them.
pub fn leaves_nothing_written(had: &[Written], now: &[Written]) -> bool {
    had.len() == now.len() && had.iter().zip(now).all(|(had, now)| is_same_place_written(had, now))
}

/// [`is_same_place`], of outputs as [`Written`] has them.
fn is_same_place_written((had, content): &Written, (now, other): &Written) -> bool {
    match (had, now) {
        (Some(was), Some(is)) => was == is && (content == other || world::kind_of(content).0 != Kind::Link),
        (Some(_), None) => false,
        (None, _) => true,
    }
}

/// Whose a file is that a result left.
enum Whose {
    Nobodys,
    /// An output of somebody is at the same path.
    Somebodys,
    /// Nobody can tell, for this reason.
    Unsure(String),
}

struct Old {
    at: PathBuf,
    /// The directory of its place.
    place: PathBuf,
    path: Below,
    content: String,
    whole: Option<Whole>,
    dir: Number,
    /// The units whose results left it.
    of: Vec<String>,
    /// The directories in which it lies, by its own path, that units have as their outputs now, and not with this file, and the
    /// outputs that come in its place.
    within: Vec<(String, PathBuf)>,
    is: Whose,
    /// Whether an output that somebody has now comes in its place, which is something else.
    gives_way: bool,
}

/// The path and the content of an output that is a directory.
pub type Whole = Rc<(Below, String)>;

/// Directories in which results had something, each with its path and the units whose results these are.
pub type Dirs = HashMap<PathBuf, (Below, Vec<String>)>;

/// An output that somebody has.
struct Has<'h> {
    unit: &'h str,
    /// Its path and its content, or nothing where the plug-in left at its place what is there.
    output: Option<(&'h Below, &'h str)>,
    /// Whether the unit has it now. Else it is of one of its results, and nobody knows which one is wanted.
    is_now: bool,
    /// Whether all in it is the unit's own, if it is a directory.
    is_own: bool,
}

/// A file that a result left.
#[derive(Clone)]
pub struct Leftover {
    /// Where it is.
    pub at: PathBuf,
    /// The path that the result had for it.
    pub path: Below,
    /// The content that it had there.
    pub content: String,
    /// The directory that was the output, where each result that left the file had it only in one.
    pub whole: Option<Whole>,
    /// Whether it is certain that nobody has it, also where it stays for what is on the way to it.
    pub is_nobodys: bool,
    /// The directories in which it lies that units have as their outputs now, and not with this file, and the outputs that come
    /// in its place.
    pub within: Vec<(String, PathBuf)>,
}

/// What was found of the files that results left.
#[derive(Default)]
pub struct Leftovers {
    /// The files that go, for each unit.
    pub goes: BTreeMap<String, Vec<Leftover>>,
    /// Where the same files are: the directories for each name. Thousands can have one name.
    gone: HashMap<OsString, HashMap<Number, PathBuf>>,
    /// Each unit that has to do with one of these files.
    concerned: HashSet<String>,
    /// The files that may be somebody's, for each unit, with the reason. They stay.
    pub stays: BTreeMap<String, Vec<(Leftover, String)>>,
    /// The outputs that units have now which were there and have one of these contents or are links. What is in a directory that is
    /// an output is not among them.
    pub there: Vec<PathBuf>,
}

impl Leftovers {
    /// Whether this path is free, or below one that is, once these files are gone.
    pub fn takes(&self, at: &Path) -> bool {
        let is_free = |above: &Path| {
            let Some(dirs) = above.file_name().and_then(|name| self.gone.get(name)) else { return false };
            // Another directory can have the number of one that is gone.
            let is_there = |dir: Number| dirs.get(&dir).is_some_and(|at| number(at) == Some(dir));
            above.parent().and_then(number).is_some_and(is_there)
        };
        !self.gone.is_empty() && at.ancestors().any(is_free)
    }

    fn takes_away(&mut self, at: &Path) {
        let (Some(name), Some(dir)) = (at.file_name(), at.parent()) else { return };
        if let Some(is) = number(dir) {
            self.gone.entry(name.to_owned()).or_default().insert(is, dir.to_owned());
        }
    }

    /// Whether this unit left one of these files, or has one in a directory of its own.
    pub fn concerns(&self, unit: &str) -> bool {
        self.concerned.contains(unit)
    }

    /// Forgets the units of which nothing comes back, and the files that do not go. Says whether there were such files.
    pub fn keep(&mut self, comes_back: impl Fn(&str) -> bool, goes: impl Fn(&Leftover) -> bool) -> bool {
        let count = |goes: &BTreeMap<String, Vec<Leftover>>| goes.values().map(Vec::len).sum::<usize>();
        let before = count(&self.goes);
        self.stays.retain(|unit, _| comes_back(unit));
        self.goes.retain(|unit, files| {
            files.retain(&goes);
            comes_back(unit) && !files.is_empty()
        });
        self.gone.clear();
        let goes: Vec<PathBuf> = self.goes.values().flatten().map(|one| one.at.clone()).collect();
        goes.iter().for_each(|at| self.takes_away(at));
        count(&self.goes) < before
    }
}

/// Files that results left, each once. It is for one moment, in which nothing is written.
pub struct Left<'l> {
    world: &'l World,
    places: &'l Places,
    store: &'l Store,
    files: Vec<Old>,
    dirs: Dirs,
    /// Which of the directories that were asked for are there, and whether one is there by itself and not by a link of its name.
    is_there: HashMap<PathBuf, Option<bool>>,
    /// Whether something is at a path that was asked for.
    is_at: HashMap<PathBuf, bool>,
    /// The directories that are as a result had them, each with the paths of all that is in it and the units whose results left it.
    wholes: BTreeMap<PathBuf, (Whole, Vec<PathBuf>, Vec<String>)>,
    by_path: HashMap<PathBuf, usize>,
    /// The files by their places ([`alike`]).
    by_place: HashMap<(Number, String), Vec<usize>>,
    contents: HashSet<String>,
    /// Which contents these can be, by a few letters of each ([`letters`]).
    letters: Letters,
    /// Their names ([`alike`]).
    names: HashSet<String>,
    marks: Marks,
    /// Each directory above one of them, with the files that are somewhere below it.
    above: HashMap<Number, Vec<usize>>,
    /// The number of each directory that was asked for, where it is there.
    numbers: HashMap<PathBuf, Option<Number>>,
    there: Vec<PathBuf>,
    /// Whether a link goes though a result had it of a unit of which nobody knows which one is wanted: it has no text of its own
    /// to lose, and that unit gets it back.
    pub links_go: bool,
}

/// A number for some letters of a content. That of a file is a digest, so few of them have the same.
fn letters(content: &str) -> u16 {
    let some = content.as_bytes().get(4..8).unwrap_or_default();
    some.iter().fold(0, |all, letter| (all << 4) ^ (all >> 12) ^ u16::from(letter & 0xf) ^ (u16::from(letter >> 6) * 9))
}

/// Which of these numbers there are.
#[derive(Default)]
struct Letters(Vec<u64>);

impl Letters {
    fn insert(&mut self, number: u16) {
        self.0.resize(1024, 0);
        self.0[usize::from(number >> 6)] |= 1 << (number & 63);
    }

    fn contains(&self, number: u16) -> bool {
        self.0.get(usize::from(number >> 6)).is_some_and(|some| some >> (number & 63) & 1 == 1)
    }
}

/// The names and the contents of some files, a bit for each, to see at once that none of them is among some others.
#[derive(Clone, Debug, Default)]
pub struct Marks {
    /// Whether one of them can have to do with any other one: a directory, a link, or one with a name that can be any ([`alike`]).
    any: bool,
    names: [u64; 4],
    contents: [u64; 4],
}

impl Marks {
    /// The marks of these outputs.
    pub fn of<'k>(outputs: impl IntoIterator<Item = &'k Kept>) -> Self {
        let mut marks = Self::default();
        for kept in outputs {
            if let Kept::Path(path, content) = kept {
                marks.add(Path::new(&path.path).file_name().unwrap_or_default(), content);
            }
        }
        marks
    }

    fn add(&mut self, name: &OsStr, content: &str) {
        match Self::bit(name) {
            Some((word, bit)) => self.names[word] |= bit,
            None => self.any = true,
        }
        self.any |= matches!(world::kind_of(content).0, Kind::Tree | Kind::Link);
        let of = usize::from(letters(content) & 0xff);
        self.contents[of >> 6] |= 1 << (of & 63);
    }

    /// The bit of a name, which is the same for two names that are [`alike`], or `None` where it can be any. This makes no copy: the
    /// outputs of all units come through here.
    fn bit(name: &OsStr) -> Option<(usize, u64)> {
        let next = |all: u8, letter: &u8| all.rotate_left(3).wrapping_mul(5) ^ letter.to_ascii_lowercase();
        let of = usize::from(name.as_bytes().iter().fold(0, next));
        (!name.is_empty() && name.is_ascii()).then_some((of >> 6, 1 << (of & 63)))
    }

    fn meets(&self, others: &Self) -> bool {
        let is_shared =
            |some: &[u64; 4], others: &[u64; 4]| some.iter().zip(others).any(|(one, other)| one & other != 0);
        self.any || others.any || is_shared(&self.names, &others.names) || is_shared(&self.contents, &others.contents)
    }
}

/// The same for each two names that a file system can take for one: it may not tell upper from lower case, and there are several
/// ways to write a letter that is not ASCII. Nothing for a name with such a letter, which can be any.
fn alike(name: &OsStr) -> String {
    name.to_str().filter(|name| name.is_ascii()).map(str::to_lowercase).unwrap_or_default()
}

/// The number of this directory, where it is one.
pub fn number(dir: &Path) -> Option<Number> {
    fs::metadata(dir).ok().filter(fs::Metadata::is_dir).map(|there| (there.dev(), there.ino()))
}

/// The path of the directory in which this path is, or nothing for one right below its place.
pub fn above(path: &str) -> &str {
    path.rfind('/').map_or("", |no| &path[..no])
}

/// Paths of directories to which no link leads. Each directory is looked at once, so this is for a moment in which nothing is written.
#[derive(Default)]
pub struct Real(RefCell<HashMap<PathBuf, Option<PathBuf>>>);

impl Real {
    /// What [`fs::canonicalize`] gives for this directory.
    pub fn of(&self, dir: &Path) -> Option<PathBuf> {
        if let Some(known) = self.0.borrow().get(dir) {
            return known.clone();
        }
        let is_dir = || fs::symlink_metadata(dir).is_ok_and(|there| there.is_dir());
        let real = match (dir.parent(), dir.file_name()) {
            (Some(above), Some(name)) if is_dir() => self.of(above).map(|above| above.join(name)),
            _ => fs::canonicalize(dir).ok(),
        };
        self.0.borrow_mut().insert(dir.to_owned(), real.clone());
        real
    }
}

/// Whether both paths are the same name in the same directory.
pub fn is_one(one: &Path, other: &Path) -> bool {
    let dir = |at: &Path| at.parent().and_then(number);
    one.file_name() == other.file_name() && dir(one).is_some_and(|is| dir(other) == Some(is))
}

/// Where something is mounted, as the kernel lists it for this process. It says so by paths with no link on the way.
fn mounts() -> std::io::Result<HashSet<PathBuf>> {
    let list = fs::read("/proc/thread-self/mountinfo")?;
    Ok(list
        .split(|letter| *letter == b'\n')
        .filter_map(|line| line.split(|letter| *letter == b' ').nth(4))
        .map(unescaped)
        .collect())
}

/// A path as it is, of which the kernel writes a space, a tab, the end of a line and a backslash as three digits after a
/// backslash.
fn unescaped(text: &[u8]) -> PathBuf {
    let mut path = Vec::with_capacity(text.len());
    let mut rest = text;
    while let [first, after @ ..] = rest {
        let number = after.get(..3).filter(|_| *first == b'\\').and_then(|digits| std::str::from_utf8(digits).ok());
        let letter = number.and_then(|digits| u8::from_str_radix(digits, 8).ok());
        path.push(letter.unwrap_or(*first));
        rest = if letter.is_some() { &after[3..] } else { after };
    }
    PathBuf::from(OsString::from_vec(path))
}

impl<'l> Left<'l> {
    /// Nothing is left yet.
    pub fn new(world: &'l World, store: &'l Store) -> Self {
        Self {
            world,
            places: world.places(),
            store,
            files: Vec::new(),
            dirs: HashMap::new(),
            is_there: HashMap::new(),
            is_at: HashMap::new(),
            wholes: BTreeMap::new(),
            by_path: HashMap::new(),
            by_place: HashMap::new(),
            contents: HashSet::new(),
            letters: Letters::default(),
            names: HashSet::new(),
            marks: Marks::default(),
            above: HashMap::new(),
            numbers: HashMap::new(),
            there: Vec::new(),
            links_go: false,
        }
    }

    /// Adds the file at this path below this place, which is as a result of this unit had it, by itself or in a `whole` directory.
    pub fn add(&mut self, place: &Path, path: &Below, unit: &str, content: &str, whole: Option<&Whole>) {
        let (at, of) = (place.join(&path.path), unit.to_owned());
        if let Some(no) = self.by_path.get(&at) {
            let file = &mut self.files[*no];
            match (world::is_any(&file.content), world::is_any(content)) {
                (false, true) => return,
                // Who had just this says more than who had something there.
                (true, false) => {
                    (file.content, file.whole, file.of) = (content.to_owned(), whole.cloned(), vec![of]);
                    self.contents.insert(content.to_owned());
                    self.letters.insert(letters(content));
                    self.marks.add(at.file_name().unwrap_or_default(), content);
                    return;
                }
                _ => {}
            }
            // A result that had it by itself left a file, whatever another one had there.
            file.whole = file.whole.take().filter(|_| whole.is_some());
            if !file.of.contains(&of) {
                file.of.push(of);
            }
            return;
        }
        let (Some(parent), Some(name)) = (at.parent(), at.file_name()) else { return };
        let Some(dir) = self.number_of(parent) else { return };
        let no = self.files.len();
        for above in parent.ancestors().take_while(|above| above.starts_with(place)) {
            if let Some(above) = self.number_of(above) {
                self.above.entry(above).or_default().push(no);
            }
        }
        self.by_place.entry((dir, alike(name))).or_default().push(no);
        self.by_path.insert(at.clone(), no);
        self.contents.insert(content.to_owned());
        self.letters.insert(letters(content));
        self.names.insert(alike(name));
        self.marks.add(name, content);
        let (place, path, content) = (place.to_owned(), path.clone(), content.to_owned());
        let (of, within, is, whole) = (vec![of], Vec::new(), Whose::Nobodys, whole.cloned());
        self.files.push(Old { at, place, path, content, whole, dir, of, within, is, gives_way: false });
    }

    /// Adds the directory with this path below this place, which has this name, and each one above it up to the place, as far as they are
    /// there: a result of this unit had something in it, or had it. Says whether the first one is there. What the unit has `now` lies
    /// in others, and these count for nothing. All of one unit come one after the other.
    pub fn add_dir(&mut self, place: &Path, name: &str, dir: &str, now: &HashSet<(&str, &str)>, unit: &str) -> bool {
        let (mut dir, mut is_first) = (dir, None);
        while !dir.is_empty() {
            let at = place.join(dir);
            let is = self.is_there(&at);
            is_first.get_or_insert(is.is_some());
            if now.contains(&(name, dir)) {
                break;
            }
            if is == Some(true) {
                match self.dirs.get_mut(&at) {
                    // Then those above have it too.
                    Some((_, of)) if of.last().is_some_and(|last| last == unit) => break,
                    Some((_, of)) => of.push(unit.to_owned()),
                    None => {
                        let below = Below { place: name.to_owned(), path: dir.to_owned() };
                        self.dirs.insert(at, (below, vec![unit.to_owned()]));
                    }
                }
            }
            dir = above(dir);
        }
        is_first.unwrap_or(true)
    }

    /// Whether something is at this path, looked at once.
    pub fn is_at(&mut self, at: &Path) -> bool {
        if let Some(known) = self.is_at.get(at) {
            return *known;
        }
        let is = fs::symlink_metadata(at).is_ok();
        self.is_at.insert(at.to_owned(), is);
        is
    }

    /// Takes over which directories are there from another look at the same moment.
    pub fn knows(&mut self, other: Self) {
        self.is_there = other.is_there;
    }

    fn is_there(&mut self, dir: &Path) -> Option<bool> {
        if let Some(known) = self.is_there.get(dir) {
            return *known;
        }
        let is = match fs::symlink_metadata(dir) {
            Ok(there) if there.is_symlink() => dir.is_dir().then_some(false),
            Ok(there) => there.is_dir().then_some(true),
            Err(_) => None,
        };
        self.is_there.insert(dir.to_owned(), is);
        is
    }

    /// Adds this directory, which is as a result of this unit had it, with the paths of all that is in it. Each of these was added
    /// by itself.
    pub fn add_whole(&mut self, at: PathBuf, whole: &Whole, inside: Vec<PathBuf>, unit: &str) {
        let (_, _, of) = self.wholes.entry(at).or_insert_with(|| (whole.clone(), inside, Vec::new()));
        if !of.iter().any(|of| of == unit) {
            of.push(unit.to_owned());
        }
    }

    /// The directories in which results had something where the one of now has nothing. Each is one that they left if nothing is in it
    /// but what results left.
    pub fn take_dirs(&mut self) -> Dirs {
        std::mem::take(&mut self.dirs)
    }

    /// Whether nothing is left.
    pub fn is_empty(&self) -> bool {
        self.files.is_empty()
    }

    fn number_of(&mut self, dir: &Path) -> Option<Number> {
        if let Some(known) = self.numbers.get(dir) {
            return *known;
        }
        let there = number(dir);
        self.numbers.insert(dir.to_owned(), there);
        there
    }

    /// Whether one of the outputs with these marks can be one of the files, or lead to one. Where it says no, [`Left::has`] finds
    /// nothing in them that a unit has now.
    pub fn can_be_among(&self, outputs: &Marks) -> bool {
        self.marks.meets(outputs)
    }

    /// These are results of this unit, and nobody knows which one is wanted.
    pub fn had<'k>(&mut self, unit: &str, results: impl IntoIterator<Item = &'k BTreeMap<String, Kept>>) {
        let mut before: Option<&BTreeMap<String, Kept>> = None;
        for outputs in results {
            // Most of what a result has another one has too, and of the same output nothing else is found.
            let is_new = |(name, kept): &(&String, &Kept)| {
                self.can_say(kept, false) && before.and_then(|before| before.get(*name)) != Some(*kept)
            };
            let new: Vec<&Kept> = outputs.iter().filter(is_new).map(|(_, kept)| kept).collect();
            self.has(unit, new, false);
            before = Some(outputs);
        }
    }

    /// This unit had something at the places of these results, and nobody knows any more what it was, nor which one is wanted.
    pub fn had_something<'k>(&mut self, unit: &str, results: impl IntoIterator<Item = &'k BTreeMap<String, Kept>>) {
        for kept in results.into_iter().flat_map(BTreeMap::values) {
            if let Kept::Path(path, content) = kept
                && (matches!(world::kind_of(content).0, Kind::Tree | Kind::Link) || self.can_be_at(path))
            {
                self.has(unit, [&Kept::Path(path.clone(), world::any_of(content))], false);
            }
        }
    }

    /// Whether this output can say something of one of the files. Nearly none can, and a store has millions of them.
    fn can_say(&self, kept: &Kept, is_now: bool) -> bool {
        let Kept::Path(path, content) = kept else { return false };
        let is_plain = content.as_bytes().first().is_some_and(u8::is_ascii_hexdigit);
        !is_plain || self.letters.contains(letters(content)) || is_now && self.can_be_at(path)
    }

    /// This unit has these outputs now, or, if not `is_now`, one of its results has them.
    pub fn has<'k>(&mut self, unit: &str, outputs: impl IntoIterator<Item = &'k Kept>, is_now: bool) {
        self.has_with(unit, outputs, is_now, true);
    }

    /// This unit has this directory now, and what others left there is in it, as the unit did not empty it. That stays, and it is
    /// not the unit's own.
    pub fn has_with_others(&mut self, unit: &str, output: &Kept) {
        self.has_with(unit, [output], true, false);
    }

    fn has_with<'k>(&mut self, unit: &str, outputs: impl IntoIterator<Item = &'k Kept>, is_now: bool, is_own: bool) {
        for kept in outputs {
            let Kept::Path(path, content) = kept else { continue };
            if !self.can_say(kept, is_now) {
                continue;
            }
            let is_dir = world::kind_of(content).0 == Kind::Tree;
            if !is_dir && !self.can_be(content) && !((is_now || world::is_any(content)) && self.can_be_at(path)) {
                continue;
            }
            let Some(at) = self.places.at(path) else { continue };
            let has = Has { unit, output: Some((path, content)), is_now, is_own };
            self.compare(&at, &has);
            if is_dir {
                self.dir(&at, path, content, &has);
            } else if self.can_be(content) {
                if is_now && at.exists() {
                    self.there.push(at.clone());
                }
                self.leads(&at, &has);
            }
        }
    }

    /// The plug-in left what is at this path for this unit, with all that is in it.
    pub fn has_left(&mut self, unit: &str, at: &Path) {
        let has = Has { unit, output: None, is_now: true, is_own: true };
        self.compare(at, &has);
        for no in self.below(at) {
            if self.files[no].at.starts_with(at) {
                self.files[no].is = Whose::Somebodys;
            } else {
                self.is_unsure(no, at, &has);
            }
        }
    }

    /// Whether one of the files can be at this path, by its name.
    fn can_be_at(&self, path: &Below) -> bool {
        let name = Path::new(&path.path).file_name().unwrap_or_default();
        let is_marked = Marks::bit(name).is_none_or(|(word, bit)| self.marks.any || self.marks.names[word] & bit != 0);
        is_marked && {
            let name = alike(name);
            name.is_empty() || self.names.contains(&name) || self.names.contains("")
        }
    }

    /// The path that a result had for each of the files.
    pub fn paths(&self) -> impl Iterator<Item = &Below> {
        self.files.iter().map(|file| &file.path)
    }

    /// Whether an output with this content can be one of the files, or lead to one.
    fn can_be(&self, content: &str) -> bool {
        self.contents.contains(content) || world::kind_of(content).0 == Kind::Link
    }

    /// Compares an output with each of the files. A file is an output only if it is at the path of that and as that is: where the
    /// unit has something else there now, its output comes in the place of the file.
    fn compare(&mut self, at: &Path, has: &Has) {
        for no in self.at_place(at) {
            let file = &self.files[no];
            // A link and the text to which it leads can both be what the unit has there.
            let is_other = has.output.is_some_and(|(path, content)| {
                *content != file.content
                    && !world::is_any(content)
                    && matches!(self.world.has(path, content), Ok(false))
            });
            if is_other && has.is_now && file.at.file_name() == at.file_name() {
                // The same name in the same directory is the same place, by whichever path.
                self.files[no].within.push((has.unit.to_owned(), at.to_owned()));
                self.files[no].gives_way = true;
            } else if file.at != at || !is_other && !(has.is_now && has.is_own) {
                self.is_unsure(no, at, has);
            } else if !is_other {
                self.files[no].is = Whose::Somebodys;
            }
        }
    }

    /// Compares what an output leads to with each of the files and with the directories above them, if it is a link.
    fn leads(&mut self, at: &Path, has: &Has) {
        let (mut to, mut is_link) = (at.to_owned(), false);
        // One of the files can be a link on the way. The system follows no more than these.
        for _ in 0..40 {
            let Ok(next) = fs::read_link(&to) else { break };
            is_link = true;
            to = to.parent().unwrap_or(&to).join(next);
            self.at_place(&to).into_iter().for_each(|no| self.is_unsure(no, at, has));
        }
        let Some(to) = is_link.then(|| fs::canonicalize(at).ok()).flatten() else { return };
        self.below(&to).into_iter().for_each(|no| self.is_unsure(no, at, has));
    }

    /// The files somewhere below this directory, by whichever path.
    fn below(&mut self, dir: &Path) -> Vec<usize> {
        self.number_of(dir).and_then(|dir| self.above.get(&dir)).cloned().unwrap_or_default()
    }

    /// The files whose place is the one at this path, as far as anybody can tell.
    fn at_place(&mut self, at: &Path) -> Vec<usize> {
        let (Some(parent), Some(name)) = (at.parent(), at.file_name()) else { return Vec::new() };
        let Some((dir, below)) = self.number_of(parent).and_then(|dir| Some((dir, self.above.get(&dir)?))) else {
            return Vec::new();
        };
        match alike(name) {
            any if any.is_empty() => below.iter().copied().filter(|no| self.files[*no].dir == dir).collect(),
            name => [name, String::new()]
                .into_iter()
                .filter_map(|name| self.by_place.get(&(dir, name)))
                .flatten()
                .copied()
                .collect(),
        }
    }

    /// Compares what is in a directory that is an output with each of the files.
    fn dir(&mut self, at: &Path, path: &Below, content: &str, has: &Has) {
        let files = self.below(at);
        if files.is_empty() {
            return;
        }
        let entries = self.store.entries(content).ok().flatten();
        for no in files {
            if entries.is_none() || !self.files[no].at.starts_with(at) {
                // By another path, or with a list that can't be read, it can be any of them.
                self.is_unsure(no, at, has);
            } else if has.is_now {
                self.files[no].within.push((has.unit.to_owned(), at.to_owned()));
            }
        }
        for (below, entry) in entries.into_iter().flatten() {
            let content = match entry {
                Entry::File(content) => content,
                Entry::Link(to) => world::link_content(&to),
                Entry::Tree(content, inside) if inside.is_empty() => content,
                Entry::Tree(..) | Entry::Gone => continue,
            };
            let path = Below { path: format!("{}/{}", path.path, below.display()), ..path.clone() };
            self.compare(&at.join(below), &Has { output: Some((&path, &content)), ..*has });
        }
    }

    fn is_unsure(&mut self, no: usize, at: &Path, has: &Has) {
        let file = &self.files[no];
        let goes = || self.links_go && world::kind_of(&file.content).0 == Kind::Link;
        // What another result of the unit itself had is nobody else's.
        if !has.is_now && (goes() || file.of.iter().any(|of| of == has.unit)) {
            return;
        }
        if let Whose::Nobodys = file.is {
            let why = match self.files[no].at == at {
                true if has.is_now => {
                    format!("it is in a directory that {} has as a whole and did not empty", has.unit)
                }
                true => format!("a result of {} had it too, and this run does not come to that unit", has.unit),
                false => format!("{} of {} may be the same file by another path", self.shown(at), has.unit),
            };
            self.files[no].is = Whose::Unsure(why);
        }
    }

    /// Why the file at this path may be somebody's, once each output was compared: nothing where it is nobody's.
    pub fn why_not_nobodys(&self, at: &Path) -> Option<String> {
        let Some(no) = self.by_path.get(at) else { return Some("its directory can't be looked at".to_owned()) };
        match &self.files[*no].is {
            Whose::Nobodys => None,
            Whose::Somebodys => Some("a unit has it now".to_owned()),
            Whose::Unsure(why) => Some(why.clone()),
        }
    }

    fn shown(&self, at: &Path) -> String {
        at.strip_prefix(self.places.root()).unwrap_or(at).display().to_string()
    }

    /// What was found, once each output was compared that somebody has. No file goes where `lost_an_output`: in this run an output
    /// of somebody went with one, though nothing here led to it. Without that, two units could take each other's away for ever.
    pub fn found(self, lost_an_output: bool) -> Leftovers {
        let (mut found, mounts) = (Leftovers::default(), LazyCell::new(mounts));
        // Nothing where it is somebody's, and else why it stays, if it does.
        let why_of = |file: &Old| match &file.is {
            Whose::Somebodys => None,
            Whose::Unsure(why) => Some(Some(why.clone())),
            Whose::Nobodys if world::is_any(&file.content) => Some(Some(NOT_KNOWN.to_owned())),
            Whose::Nobodys if lost_an_output => Some(Some("an output went with such a file in this run".to_owned())),
            Whose::Nobodys => Some(self.on_the_way(file, mounts.as_ref())),
        };
        let mut whys: Vec<Option<Option<String>>> = self.files.iter().map(why_of).collect();
        for (at, (whole, inside, of)) in &self.wholes {
            let inside: Option<Vec<usize>> = inside.iter().map(|at| self.by_path.get(at).copied()).collect();
            let Some(inside) = inside.filter(|inside| inside.iter().all(|no| whys[*no] == Some(None))) else {
                continue;
            };
            found.takes_away(at);
            let mut within: Vec<(String, PathBuf)> = Vec::new();
            for no in inside {
                // It goes with the directory, and not by itself.
                whys[no] = None;
                within.extend(self.files[no].within.iter().cloned());
            }
            within.sort_unstable();
            within.dedup();
            found.concerned.extend(within.iter().map(|(unit, _)| unit.clone()));
            let (path, content) = (**whole).clone();
            let one = Leftover { at: at.clone(), path, content, whole: Some(whole.clone()), is_nobodys: true, within };
            for unit in of {
                found.concerned.insert(unit.clone());
                found.goes.entry(unit.clone()).or_default().push(one.clone());
            }
        }
        for (file, why) in self.files.iter().zip(whys) {
            let Some(why) = why else { continue };
            // What lies in a directory that was an output goes with that or not at all.
            let why = why.or_else(|| file.whole.is_some().then(|| IN_A_WHOLE.to_owned()));
            if why.is_none() {
                found.takes_away(&file.at);
            }
            found.concerned.extend(file.within.iter().map(|(unit, _)| unit.clone()));
            let (at, path, content) = (file.at.clone(), file.path.clone(), file.content.clone());
            let one = Leftover {
                at,
                path,
                content,
                whole: file.whole.clone(),
                is_nobodys: matches!(file.is, Whose::Nobodys),
                within: file.within.clone(),
            };
            for unit in &file.of {
                found.concerned.insert(unit.clone());
                match &why {
                    Some(why) => found.stays.entry(unit.clone()).or_default().push((one.clone(), why.clone())),
                    None => found.goes.entry(unit.clone()).or_default().push(one.clone()),
                }
            }
        }
        Leftovers { there: self.there, ..found }
    }

    /// Why the path of a file may be another one than it says, if it may: a link or a mount is on the way to it from its place. A
    /// link that a result left goes as a file does. But one that does not lead to a file stays, as the paths below it do not say
    /// that they lead through it, unless an output comes in its place.
    fn on_the_way(&self, file: &Old, mounts: Result<&HashSet<PathBuf>, &std::io::Error>) -> Option<String> {
        let mounts = match mounts {
            Ok(mounts) => mounts,
            Err(error) => {
                return Some(format!("nobody can tell whether something is mounted on the way to it ({error})"));
            }
        };
        let unread =
            |at: &Path, error: std::io::Error| Some(format!("{} can't be looked at ({error})", self.shown(at)));
        let (mut at, mut real) = match fs::canonicalize(&file.place) {
            Ok(real) => (file.place.clone(), real),
            Err(error) => return unread(&file.place, error),
        };
        for name in Path::new(&file.path.path) {
            at.push(name);
            real.push(name);
            match fs::symlink_metadata(&at) {
                Ok(there) if there.is_symlink() => {
                    if at != file.at || !file.gives_way && !at.is_file() {
                        return Some(format!("{} is a symbolic link", self.shown(&at)));
                    }
                }
                Ok(_) if mounts.contains(&real) => return Some(format!("something is mounted at {}", self.shown(&at))),
                Ok(_) => {}
                Err(error) => return unread(&at, error),
            }
        }
        None
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_path_in_the_list_of_mounts_is_read_as_it_is() {
        for (text, path) in
            [("/a", "/a"), (r"/a\040b/\134c", r"/a b/\c"), (r"/a\0", r"/a\0"), (r"/\999", r"/\999"), ("", "")]
        {
            assert_eq!(unescaped(text.as_bytes()), PathBuf::from(path), "{text}");
        }
    }

    /// Of each two outputs, the rule on outputs as their files have them says what the rule on read outputs says.
    #[test]
    fn the_rule_on_written_outputs_is_the_rule_on_read_ones() {
        let contents = [world::digest(b"x"), world::digest(b"y"), world::link_content(b"t"), world::link_content(b"u")];
        let (other, inside) = (Below { place: "p".to_owned(), path: "a".to_owned() }, Below::from("p/a"));
        let paths = [None, Some(Below::from("a")), Some(Below::from("b")), Some(other), Some(inside)];
        let all: Vec<Kept> = paths
            .iter()
            .flat_map(|path| {
                contents.iter().map(move |content| match path {
                    None => Kept::Text(content.clone()),
                    Some(path) => Kept::Path(path.clone(), content.clone()),
                })
            })
            .collect();
        // As a file has each: the text of its path.
        let texts: Vec<Option<std::borrow::Cow<str>>> = all
            .iter()
            .map(|kept| match kept {
                Kept::Text(_) => None,
                Kept::Path(path, _) => Some(crate::file::written_below(path)),
            })
            .collect();
        let written = |place: usize| -> Written<'_> {
            let content = match &all[place] {
                Kept::Text(content) | Kept::Path(_, content) => content.as_str(),
            };
            (texts[place].as_deref().map(crate::file::parts), content)
        };
        let mut differ = 0;
        for (one, had) in all.iter().enumerate() {
            for (other, now) in all.iter().enumerate() {
                let same = is_same_place(had, now);
                assert_eq!(same, is_same_place_written(&written(one), &written(other)), "{had:?} {now:?}");
                differ += usize::from(!same);
            }
        }
        assert!(differ > 0 && differ < all.len() * all.len(), "{differ}");
    }

    /// Marks say no only where [`Left::has`] finds nothing. Each of these outputs has to do with the file that was left by one thing
    /// alone, but the last, which has nothing to do with it.
    #[test]
    fn marks_leave_out_nothing_that_can_be_a_file_that_was_left() {
        let root = std::env::temp_dir().join(format!("incremental-marks-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        let store = Store::open(&root.join("store")).unwrap();
        let (old, new) = (world::digest(b"old"), world::digest(b"new"));
        let cases = [
            ("the name", "a.o", "out/a.o", new.clone(), true),
            ("the name in upper case", "a.o", "out/A.o", new.clone(), true),
            ("the content", "a.o", "out/b.o", old.clone(), true),
            ("a name that can be any", "a.o", "out/\u{e4}.o", new.clone(), true),
            ("the name of the file, which can be any", "\u{e4}.o", "out/b.o", new.clone(), true),
            ("a link", "a.o", "way", world::link_content(b"out"), true),
            ("a directory", "a.o", "out", format!("tree {new}"), true),
            ("nothing", "a.o", "out/b.o", new.clone(), false),
        ];
        for (no, (case, left, output, content, is_something)) in cases.into_iter().enumerate() {
            let dir = root.join(no.to_string());
            fs::create_dir_all(dir.join("out")).unwrap();
            ["a.o", "\u{e4}.o", "b.o"].iter().for_each(|name| fs::write(dir.join("out").join(name), "old").unwrap());
            std::os::unix::fs::symlink("out", dir.join("way")).unwrap();
            let below = |path: &str| Below { place: String::new(), path: path.to_owned() };
            let (world, output) = (World::new(&dir), Kept::Path(below(output), content));
            let mut all = Left::new(&world, &store);
            all.add(&dir, &below(&format!("out/{left}")), "one", &old, None);
            let can_be = all.can_be_among(&Marks::of([&output]));
            all.has("two", [&output], true);
            let file = &all.files[0];
            let is_found = !matches!(file.is, Whose::Nobodys) || !file.within.is_empty() || !all.there.is_empty();
            assert_eq!((is_found, can_be), (is_something, is_something), "{case}");
        }
        fs::remove_dir_all(&root).unwrap();
    }
}
