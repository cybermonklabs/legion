//! What a status foresees at the places of the outputs that a run would put back from the store, and at the places that the
//! start of a run writes before any unit: what lies there then.
//!
//! A unit that needs one whose outputs are put back is decided as the run decides it after that, from what lies at those
//! places then, and not from what lies there now. A question about such a place, about what is below it, or about a
//! directory above it, has its answer from the content that the record of that unit has, as the store has it. Where that
//! does not say the answer, as below a symbolic link that is put back, the question is not answered, and a unit whose record
//! has it waits: nothing is said on a guess. Nothing of this is written anywhere.
//!
//! The start of a run is the host's: it puts files back from its own cache and removes what no plan holds any more, before
//! the first unit is decided ([`START`]). A status hears what it writes as [`StartPut`]s, and every unit is decided from what
//! lies there after it. The host answers its own questions from the same writes, so an answer of the host that rests on such
//! a place counts as told ([`crate::world::World::foreseen_by`]).

use crate::message::{Answer, Question};
use crate::world::{LINK, digest, is_answer, link_content};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::{Path, PathBuf};

/// The name under which a status foresees what the start of a run writes. No unit has it: a unit is named by the host, and
/// this is no name that a host gives.
pub const START: &str = "the start of the run";

/// What the start of a run leaves at a path, as its host says it to a status.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum StartPut {
    /// Nothing: what is there is removed, with all below it, but for what the start puts below it after that.
    Gone,
    /// A directory that holds what the start puts below it, and nothing else.
    Dir,
    /// A file with the bytes of this one, which is there now, and whether its owner may run it.
    File(PathBuf, bool),
    /// A symbolic link that leads to these bytes.
    Link(Vec<u8>),
}

/// What lies at a path, by its content as the store has it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Entry {
    /// A file, with its content.
    File(String),
    /// A directory, with its content and the name and the kind of each entry, in the order of their names.
    Tree(String, Vec<(Vec<u8>, &'static str)>),
    /// A symbolic link, with where it leads.
    Link(Vec<u8>),
    /// Nothing: the start of the run removes what is there.
    Gone,
}

impl Entry {
    /// The kind, as a list of a directory says it. Nothing that is gone is in a list.
    pub fn kind(&self) -> &'static str {
        match self {
            Self::File(_) => "file",
            Self::Tree(..) => "directory",
            Self::Link(_) => "link",
            Self::Gone => "nothing",
        }
    }
}

/// The kind of an entry of a directory that the store keeps, by its content in the list.
pub fn kind_in_list(content: &[u8]) -> &'static str {
    if content.starts_with(LINK) {
        "link"
    } else if content.starts_with(b"tree ") {
        "directory"
    } else {
        "file"
    }
}

/// Where a path leads, once the outputs that are put back are in their places.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Reach {
    /// To a place where no output that is put back is on the way: the disk has the answer, but where an output is put back
    /// below it ([`Foreseen::above`]).
    Disk(PathBuf),
    /// Into an output that is put back: its place, and the names below it. Where a `..` comes at what is no directory there,
    /// the names go on with it and with the rest of the path: they lead to nothing, or through a link.
    Below(PathBuf, Vec<Vec<u8>>),
    /// Out of a place that is foreseen, by a `..` at its root, on to this path, which is in no such place: the same question
    /// about this path has the answer, and not the one asked, which goes through that place before it is there.
    Out(PathBuf),
    /// Nobody can tell before the outputs are back, as where a path goes on through more links than the kernel follows.
    Untold,
}

/// What lies below an output that is put back, at the end of a path.
enum Found<'a> {
    Is(&'a Entry),
    /// Nothing, as nothing of that name is in a directory.
    Missing,
    /// Nothing, as a file is on the way.
    NotADirectory,
    Untold,
    /// What lies at this path: a link that the start puts leads there, on the way or at the end.
    Through(PathBuf),
}

/// What a question about a path below a place that is foreseen has for an answer.
pub enum Answered {
    /// This one.
    Is(Answer),
    /// None that can be said before the output is back.
    Untold,
    /// That of the same question about this path, to which a link that the start puts leads.
    Again(PathBuf),
}

/// The outputs that a status foresees to be put back, from the first one on.
#[derive(Default)]
pub struct Foreseen {
    /// Each by its place, which no link leads to any more, with the unit that puts it there.
    roots: BTreeMap<PathBuf, String>,
    /// What lies at each of them and below them, by path.
    entries: HashMap<PathBuf, Entry>,
    /// The directories that can be written in by then: a file that is put back makes its directory writable.
    pub writable: BTreeSet<PathBuf>,
    /// How many outputs were added, so that a kept answer from before one of them is looked at again.
    pub count: u64,
    /// Each question whose answer this could not say, with the unit that puts back what it is about.
    pub untold: HashMap<Question, String>,
}

impl Foreseen {
    /// Whether anything is foreseen.
    pub fn is_empty(&self) -> bool {
        self.roots.is_empty()
    }

    /// Adds what lies at `at` and below it once `unit` put it back: each entry by its path below it, the place itself with
    /// the empty path.
    pub fn add(&mut self, at: PathBuf, unit: &str, entries: Vec<(PathBuf, Entry)>) {
        for (below, entry) in entries {
            let path = if below.as_os_str().is_empty() { at.clone() } else { at.join(below) };
            self.entries.insert(path, entry);
        }
        self.roots.insert(at, unit.to_owned());
        self.count += 1;
    }

    /// The output that is put back at this place, where one is.
    pub fn root(&self, at: &Path) -> Option<&str> {
        self.roots.get(at).map(String::as_str)
    }

    /// The kind of what is put back at this place, as a list of a directory says it.
    pub fn kind_at(&self, at: &Path) -> &'static str {
        self.entries.get(at).map_or("file", Entry::kind)
    }

    /// A unit that puts back an output, where nothing says which one.
    pub fn any_unit(&self) -> &str {
        self.roots.values().next().map_or("", String::as_str)
    }

    /// The outputs that are put back below this directory, each with the unit and the first name below it on the way.
    pub fn above<'a, 'b>(&'a self, dir: &'b Path) -> impl Iterator<Item = (&'a Path, &'a str, &'a [u8])> + use<'a, 'b> {
        let below = self.roots.range(dir.to_owned()..).take_while(move |(root, _)| root.starts_with(dir));
        below.filter(move |(root, _)| *root != dir).filter_map(move |(root, unit)| {
            let name = root.strip_prefix(dir).ok()?.iter().next()?;
            Some((root.as_path(), unit.as_str(), std::os::unix::ffi::OsStrExt::as_bytes(name)))
        })
    }

    /// The unit that puts back the output in which this reach ends, or above which it ends.
    pub fn unit_of(&self, reach: &Reach) -> Option<&str> {
        match reach {
            Reach::Below(root, _) => self.root(root),
            Reach::Disk(at) | Reach::Out(at) => self.above(at).next().map(|(_, unit, _)| unit),
            Reach::Untold => None,
        }
    }

    /// A unit, other than the start, that puts back an output in which this reach ends or above which it ends: one whose
    /// output the host does not know of before it is back. `None` where only the start writes there.
    pub fn unit_besides_start(&self, reach: &Reach) -> Option<&str> {
        let mut units: Box<dyn Iterator<Item = &str>> = match reach {
            Reach::Below(root, _) => Box::new(self.root(root).into_iter()),
            Reach::Disk(at) | Reach::Out(at) => Box::new(self.above(at).map(|(_, unit, _)| unit)),
            Reach::Untold => Box::new(self.roots.values().map(String::as_str)),
        };
        units.find(|unit| *unit != START)
    }

    /// Whether the start of the run writes what lies at this place, where something is foreseen there.
    pub fn is_start(&self, root: &Path) -> bool {
        self.root(root) == Some(START)
    }

    /// Whether the start of the run removes what lies at this place.
    pub fn is_gone(&self, root: &Path) -> bool {
        matches!(self.entries.get(root), Some(Entry::Gone))
    }

    /// What lies at a path once it is put back, where that is foreseen.
    pub fn entry(&self, path: &Path) -> Option<&Entry> {
        self.entries.get(path)
    }

    fn find(&self, root: &Path, names: &[Vec<u8>], follow: bool) -> Found<'_> {
        let mut at = root.to_owned();
        let Some(mut entry) = self.entries.get(&at) else { return Found::Untold };
        // A link that the start puts is the host's checkout of a file of its cache, which is there: the run finds what lies
        // where it leads. One that a unit's output puts back can lead into what is not back yet.
        let is_start = self.is_start(root);
        let leads = |at: &Path, to: &[u8], rest: &[Vec<u8>]| {
            let mut to = at.parent().unwrap_or(at).join(std::ffi::OsStr::from_bytes(to));
            rest.iter().for_each(|name| to.push(std::ffi::OsStr::from_bytes(name)));
            Found::Through(to)
        };
        for (index, name) in names.iter().enumerate() {
            match entry {
                Entry::Tree(..) => {
                    at.push(std::ffi::OsStr::from_bytes(name));
                    match self.entries.get(&at) {
                        Some(below) => entry = below,
                        None => return Found::Missing,
                    }
                }
                Entry::File(_) => return Found::NotADirectory,
                Entry::Gone => return Found::Missing,
                Entry::Link(to) if is_start => return leads(&at, to, &names[index..]),
                Entry::Link(_) => return Found::Untold,
            }
        }
        match entry {
            Entry::Gone => Found::Missing,
            Entry::Link(to) if follow && is_start => leads(&at, to, &[]),
            Entry::Link(_) if follow => Found::Untold,
            _ => Found::Is(entry),
        }
    }

    /// The answer to a question about what lies in an output that is put back, or where the start puts, as far as this can
    /// say it.
    pub fn answer_below(&self, question: &Question, root: &Path, names: &[Vec<u8>]) -> Answered {
        let follow = !matches!(question, Question::Link(_));
        let found = self.find(root, names, follow);
        let listed = |kinds: &[(Vec<u8>, &str)], without: &[String]| {
            let mut list = Vec::new();
            for (name, kind) in kinds.iter().filter(|(name, _)| without.iter().all(|one| one.as_bytes() != name)) {
                add(&mut list, name);
                add(&mut list, kind.as_bytes());
            }
            Answer::Found(digest(&list))
        };
        Answered::Is(match (question, found) {
            (_, Found::Untold) => return Answered::Untold,
            (_, Found::Through(to)) => return Answered::Again(to),
            (Question::OthersIn(..), Found::Missing) => Answer::Found(digest(&[])),
            (_, Found::Missing | Found::NotADirectory) => Answer::Absent,
            (Question::File(_), Found::Is(Entry::File(content))) => Answer::Found(content.clone()),
            (Question::File(_) | Question::Link(_), Found::Is(entry)) => Answer::Found(match entry {
                Entry::Link(to) => link_content(to),
                Entry::File(_) | Entry::Tree(..) | Entry::Gone => entry.kind().to_owned(),
            }),
            // The run makes each directory for this user. A host can take the right to write from a file that is put back.
            (Question::May(..), Found::Is(Entry::Tree(..))) => Answer::Found("yes".to_owned()),
            (Question::May(_, what), Found::Is(Entry::File(content))) if what == "run" => {
                Answer::Found(if content.ends_with(" x") { "yes" } else { "no" }.to_owned())
            }
            (Question::Tree(_), Found::Is(Entry::File(content) | Entry::Tree(content, _))) => {
                Answer::Found(content.clone())
            }
            (Question::Dir(_), Found::Is(Entry::Tree(_, kinds))) => listed(kinds, &[]),
            (Question::DirWithout(_, without) | Question::OthersIn(_, without), Found::Is(Entry::Tree(_, kinds))) => {
                listed(kinds, without)
            }
            (Question::Dir(_) | Question::DirWithout(..) | Question::OthersIn(..), Found::Is(_)) => Answer::Absent,
            _ => return Answered::Untold,
        })
    }

    /// Says that this question was not answered, because of what this unit puts back.
    pub fn untell(&mut self, question: &Question, unit: Option<&str>) {
        let unit = unit.or_else(|| self.roots.values().next().map(String::as_str)).unwrap_or_default();
        self.untold.insert(question.clone(), unit.to_owned());
    }
}

/// A list of a directory with these entries in place of those of the same names, as `dir` of the world makes it: an entry of
/// no kind is one that is removed.
pub fn listed_with(
    on_disk: Vec<(Vec<u8>, &'static str)>,
    put: &[(&[u8], Option<&'static str>)],
    without: &[String],
) -> Answer {
    let mut all: BTreeMap<Vec<u8>, &str> = on_disk.into_iter().collect();
    for (name, kind) in put {
        match kind {
            Some(kind) => drop(all.insert(name.to_vec(), kind)),
            None => drop(all.remove(*name)),
        }
    }
    let mut list = Vec::new();
    for (name, kind) in all.iter().filter(|(name, _)| without.iter().all(|one| one.as_bytes() != name.as_slice())) {
        add(&mut list, name);
        add(&mut list, kind.as_bytes());
    }
    Answer::Found(digest(&list))
}

fn add(list: &mut Vec<u8>, part: &[u8]) {
    list.extend_from_slice(&(part.len() as u64).to_le_bytes());
    list.extend_from_slice(part);
}

/// Whether the run can put an output at its place `at`, as [`crate::store::Store::restore`] puts it there, once the
/// directories in `writable` were made writable: `Ok(None)` where it can, `Ok(Some(dir))` where it can once it makes `dir`
/// writable, as it does for a file that is there in a directory of this user, and else the path that the system would
/// name, with its error. It changes nothing. Below a directory that is there and that the output replaces, it needs each
/// directory to be read, and each that has entries to be written in: the run does not make them writable. A directory
/// that the output does not replace, because it is not the unit's own (`dir_goes` false), is left where it stands: the
/// run can not put the output there, and the system's word for it is `EISDIR`, as an open of a directory gives it.
pub fn can_put(
    at: &Path,
    is_tree: bool,
    dir_goes: bool,
    writable: &BTreeSet<PathBuf>,
) -> Result<Option<PathBuf>, (PathBuf, io::Error)> {
    let Some(parent) = at.parent() else { return Err((at.to_owned(), ErrorKind::InvalidInput.into())) };
    let may_write = |dir: &Path| match writable.contains(dir) {
        true => Ok(()),
        false => access(dir, libc::W_OK | libc::X_OK),
    };
    let (first, top) = first_dir(parent)?;
    if let Some(top) = top {
        // The run makes `top` in `first`, and each below it in the one before.
        return match may_write(first) {
            Ok(()) => Ok(None),
            Err(error) if error.raw_os_error() == Some(libc::EACCES) => Err((first.to_owned(), error)),
            Err(error) => Err((top.to_owned(), error)),
        };
    }
    let mut plan = None;
    match may_write(parent) {
        Ok(()) => {}
        Err(error) if error.raw_os_error() == Some(libc::EROFS) => return Err((at.to_owned(), error)),
        Err(error) if error.raw_os_error() == Some(libc::EACCES) && !is_tree && makes_writable(parent, at) => {
            plan = Some(parent.to_owned());
        }
        Err(error) => return Err((parent.to_owned(), error)),
    }
    match fs::symlink_metadata(at) {
        Ok(there) if there.is_dir() => {
            if !dir_goes {
                return Err((at.to_owned(), io::Error::from_raw_os_error(libc::EISDIR)));
            }
            removable(at)?;
        }
        Err(error) if !is_answer(&error) => return Err((at.to_owned(), error)),
        _ => {}
    }
    Ok(plan)
}

/// The first directory that is there from `dir` up, with the topmost one below it on the way, which the run makes first,
/// where `dir` is not there.
fn first_dir(dir: &Path) -> Result<(&Path, Option<&Path>), (PathBuf, io::Error)> {
    let mut on_the_way = None;
    for one in dir.ancestors() {
        match fs::metadata(one) {
            Ok(there) if there.is_dir() => return Ok((one, on_the_way)),
            Ok(_) => return Err((one.to_owned(), io::Error::from_raw_os_error(libc::ENOTDIR))),
            // A link that leads to nothing is there: no directory can be made in its place, nor below it.
            Err(_) if fs::symlink_metadata(one).is_ok() => {
                return Err((one.to_owned(), io::Error::from_raw_os_error(libc::EEXIST)));
            }
            Err(error) if !is_answer(&error) => return Err((one.to_owned(), error)),
            Err(_) => on_the_way = Some(one),
        }
    }
    Err((dir.to_owned(), ErrorKind::NotFound.into()))
}

/// Whether the run makes this directory writable to put back a file that is at `at`: where this user has it, and only
/// its write bit is not set.
fn makes_writable(dir: &Path, at: &Path) -> bool {
    let Ok(there) = fs::metadata(dir) else { return false };
    let mode = there.mode();
    fs::symlink_metadata(at).is_ok()
        && there.uid() == unsafe { libc::geteuid() }
        && mode & 0o200 == 0
        && mode & 0o100 != 0
}

/// Whether a directory that is there can be removed with all in it, as the run removes it.
fn removable(dir: &Path) -> Result<(), (PathBuf, io::Error)> {
    access(dir, libc::R_OK | libc::X_OK).map_err(|error| (dir.to_owned(), error))?;
    let entries = fs::read_dir(dir).and_then(Iterator::collect::<io::Result<Vec<_>>>);
    let entries = entries.map_err(|error| (dir.to_owned(), error))?;
    if !entries.is_empty() {
        access(dir, libc::W_OK | libc::X_OK).map_err(|error| (dir.to_owned(), error))?;
    }
    for entry in entries {
        if entry.file_type().map_err(|error| (entry.path(), error))?.is_dir() {
            removable(&entry.path())?;
        }
    }
    Ok(())
}

/// Whether this user may do this with this path, as the kernel says.
fn access(path: &Path, mode: libc::c_int) -> io::Result<()> {
    let path = CString::new(path.as_os_str().as_bytes()).map_err(|_| io::Error::from(ErrorKind::InvalidInput))?;
    let done = unsafe { libc::faccessat(libc::AT_FDCWD, path.as_ptr(), mode, libc::AT_EACCESS) };
    if done == 0 { Ok(()) } else { Err(io::Error::last_os_error()) }
}

use std::ffi::CString;
use std::fs;
use std::io::{self, ErrorKind};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;

#[cfg(test)]
mod tests {
    use super::*;

    /// The kernel takes no name as long as this one, so nobody knows what is there, and nothing can be foreseen.
    #[test]
    fn nothing_is_foreseen_to_be_put_where_nobody_can_look() {
        let root = std::env::temp_dir().join(format!("incremental-put-{}", std::process::id()));
        fs::create_dir_all(&root).unwrap();
        let long = "x".repeat(300);
        let can = [root.join("new/out"), root.join("out"), root.join(&long), root.join(&long).join("out")]
            .map(|at| can_put(&at, false, true, &BTreeSet::new()).is_ok());
        fs::remove_dir_all(&root).unwrap();
        assert_eq!(can, [true, true, false, false]);
    }
}
