//! The files that other results of a unit left in the project, at places where the one that is put back has nothing.
//!
//! Such a file goes only where it is certain that nobody has it. A path alone does not say that: it can lead through a link or a
//! mount, and a file system can take two names for one. So each output that somebody has is compared by its place, which is
//! the directory by its number and the name in it. Where one of them can be the file by another way than by the file's own path,
//! nobody can tell whose it is. Then it stays, and the unit runs instead of being put back. A number never makes a file go.

use crate::foreseen::Entry;
use crate::message::Kept;
use crate::place::{Below, Places};
use crate::store::Store;
use crate::world::{self, Kind};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::ffi::OsStr;
use std::fs::{self, File};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

/// Device and inode.
type Number = (u64, u64);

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
    dir: Number,
    /// The units whose results left it, each with the name of the output.
    of: Vec<(String, String)>,
    /// The directories in which it lies, by its own path, that units have as their outputs now, and not with this file.
    within: Vec<(String, PathBuf)>,
    is: Whose,
}

/// An output that somebody has.
struct Has<'h> {
    unit: &'h str,
    /// Its content, or nothing where the plug-in left at its place what is there.
    content: Option<&'h str>,
    /// Whether the unit has it now. Else it is of one of its results, and nobody knows yet which one is wanted.
    is_now: bool,
}

/// A file that goes.
pub struct Goes {
    /// Where it is.
    pub at: PathBuf,
    /// The path that the result had for it.
    pub path: Below,
    /// The content that it had there.
    pub content: String,
    /// The directories in which it lies that units have as their outputs now, and not with this file.
    pub within: Vec<(String, PathBuf)>,
}

/// What was found of the files that results left.
#[derive(Default)]
pub struct Leftovers {
    /// The files that go, for each unit.
    pub goes: BTreeMap<String, Vec<Goes>>,
    /// The same files.
    gone: HashSet<PathBuf>,
    /// Each unit that has to do with one of these files.
    concerned: HashSet<String>,
    /// Each unit of which a file may be somebody's: the name of the output, the file, and why.
    pub unsure: BTreeMap<String, (String, PathBuf, String)>,
    /// The outputs with one of these contents, and those that are links, which were there.
    pub there: Vec<PathBuf>,
}

impl Leftovers {
    /// Whether this path is free, or below one that is, once these files are gone.
    pub fn takes(&self, at: &Path) -> bool {
        !self.gone.is_empty() && at.ancestors().any(|above| self.gone.contains(above))
    }

    /// Whether this unit left one of these files, or has one in a directory of its own.
    pub fn concerns(&self, unit: &str) -> bool {
        self.concerned.contains(unit)
    }

    /// Forgets the units of which nothing comes back, and the files that do not go.
    pub fn keep(&mut self, comes_back: impl Fn(&str) -> bool, goes: impl Fn(&Goes) -> bool) {
        self.unsure.retain(|unit, _| comes_back(unit));
        self.goes.retain(|unit, files| {
            files.retain(&goes);
            comes_back(unit) && !files.is_empty()
        });
        self.gone = self.goes.values().flatten().map(|one| one.at.clone()).collect();
    }

    /// The files were taken away. One that is still there is in the way like any other.
    pub fn went(&mut self) {
        self.gone.clear();
    }
}

/// Files that results left, each once. It is for one moment, in which nothing is written.
pub struct Left<'l> {
    places: &'l Places,
    store: &'l Store,
    files: Vec<Old>,
    by_path: HashMap<PathBuf, usize>,
    /// The files by their places ([`alike`]).
    by_place: HashMap<(Number, String), Vec<usize>>,
    contents: HashSet<String>,
    /// Each directory above one of them, with the files that are somewhere below it.
    above: HashMap<Number, Vec<usize>>,
    /// The number of each directory that was asked for, where it is there.
    numbers: HashMap<PathBuf, Option<Number>>,
    there: Vec<PathBuf>,
}

/// The same for each two names that a file system can take for one: it may not tell upper from lower case, and there are several
/// ways to write a letter that is not ASCII. Nothing for a name with such a letter, which can be any.
fn alike(name: &OsStr) -> String {
    name.to_str().filter(|name| name.is_ascii()).map(str::to_lowercase).unwrap_or_default()
}

impl<'l> Left<'l> {
    /// Nothing is left yet.
    pub fn new(places: &'l Places, store: &'l Store) -> Self {
        Self {
            places,
            store,
            files: Vec::new(),
            by_path: HashMap::new(),
            by_place: HashMap::new(),
            contents: HashSet::new(),
            above: HashMap::new(),
            numbers: HashMap::new(),
            there: Vec::new(),
        }
    }

    /// Adds the file at this path below this place, which is as a result of this unit had it.
    pub fn add(&mut self, place: &Path, path: &Below, unit: &str, output: &str, content: &str) {
        let (at, of) = (place.join(&path.path), (unit.to_owned(), output.to_owned()));
        if let Some(no) = self.by_path.get(&at) {
            self.files[*no].of.push(of);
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
        let (place, path, content) = (place.to_owned(), path.clone(), content.to_owned());
        self.files.push(Old { at, place, path, content, dir, of: vec![of], within: Vec::new(), is: Whose::Nobodys });
    }

    /// Whether nothing is left.
    pub fn is_empty(&self) -> bool {
        self.files.is_empty()
    }

    fn number_of(&mut self, dir: &Path) -> Option<Number> {
        if let Some(known) = self.numbers.get(dir) {
            return *known;
        }
        let there = fs::metadata(dir).ok().filter(fs::Metadata::is_dir).map(|there| (there.dev(), there.ino()));
        self.numbers.insert(dir.to_owned(), there);
        there
    }

    /// This unit has these outputs now, or, if not `is_now`, one of its results has them.
    pub fn has<'k>(&mut self, unit: &str, outputs: impl IntoIterator<Item = &'k Kept>, is_now: bool) {
        for kept in outputs {
            let Kept::Path(path, content) = kept else { continue };
            let is_dir = world::kind_of(content).0 == Kind::Tree;
            if !is_now && !is_dir && !self.can_be(content) {
                continue;
            }
            let Some(at) = self.places.at(path) else { continue };
            let has = Has { unit, content: Some(content), is_now };
            self.compare(&at, &has);
            if is_dir {
                self.dir(&at, content, &has);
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
        let has = Has { unit, content: None, is_now: true };
        self.compare(at, &has);
        for no in self.below(at) {
            if self.files[no].at.starts_with(at) {
                self.files[no].is = Whose::Somebodys;
            } else {
                self.is_unsure(no, at, &has);
            }
        }
    }

    /// Whether an output with this content can be one of the files, or lead to one.
    fn can_be(&self, content: &str) -> bool {
        self.contents.contains(content) || world::kind_of(content).0 == Kind::Link
    }

    /// Compares an output with each of the files.
    fn compare(&mut self, at: &Path, has: &Has) {
        for no in self.at_place(at) {
            if self.files[no].at != at {
                self.is_unsure(no, at, has);
            } else if has.is_now || has.content == Some(&self.files[no].content) {
                // An older result with another content had another file there.
                self.files[no].is = Whose::Somebodys;
            }
        }
    }

    /// Compares what an output leads to with each of the files and with the directories above them, if it is a link.
    fn leads(&mut self, at: &Path, has: &Has) {
        let Some(to) = at.is_symlink().then(|| fs::canonicalize(at).ok()).flatten() else { return };
        self.at_place(&to).into_iter().chain(self.below(&to)).for_each(|no| self.is_unsure(no, at, has));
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
    fn dir(&mut self, at: &Path, content: &str, has: &Has) {
        let files = self.below(at);
        if files.is_empty() {
            return;
        }
        let entries = self.store.entries(content).ok().flatten();
        for no in files {
            if has.is_now && self.files[no].of.iter().all(|(unit, _)| unit == has.unit) {
                // It is in the unit's own directory, by whichever path, and that is put back as a whole or left as it is.
                self.files[no].is = Whose::Somebodys;
            } else if entries.is_none() || !self.files[no].at.starts_with(at) {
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
                Entry::Tree(..) | Entry::Gone => continue,
            };
            self.compare(&at.join(below), &Has { content: Some(&content), ..*has });
        }
    }

    fn is_unsure(&mut self, no: usize, at: &Path, has: &Has) {
        if let Whose::Nobodys = self.files[no].is {
            let why = format!("{} of {} may be the same file by another path", self.shown(at), has.unit);
            self.files[no].is = Whose::Unsure(why);
        }
    }

    fn shown(&self, at: &Path) -> String {
        at.strip_prefix(self.places.root()).unwrap_or(at).display().to_string()
    }

    /// What was found, once each output was compared that somebody has. No file goes where `lost_an_output`: in this run an output
    /// of somebody went with one, though nothing here led to it. Without that, two units could take each other's away for ever.
    pub fn found(self, lost_an_output: bool) -> Leftovers {
        let mut found = Leftovers::default();
        for file in &self.files {
            let why = match &file.is {
                Whose::Somebodys => continue,
                Whose::Unsure(why) => Some(why.clone()),
                Whose::Nobodys if lost_an_output => Some("an output went with such a file in this run".to_owned()),
                Whose::Nobodys => self.on_the_way(file),
            };
            if why.is_none() {
                found.gone.insert(file.at.clone());
            }
            found.concerned.extend(file.within.iter().map(|(unit, _)| unit.clone()));
            for (unit, output) in &file.of {
                found.concerned.insert(unit.clone());
                match &why {
                    Some(why) => {
                        drop(found.unsure.insert(unit.clone(), (output.clone(), file.at.clone(), why.clone())))
                    }
                    None => {
                        let (at, path, content) = (file.at.clone(), file.path.clone(), file.content.clone());
                        let within = file.within.clone();
                        found.goes.entry(unit.clone()).or_default().push(Goes { at, path, content, within });
                    }
                }
            }
        }
        Leftovers { there: self.there, ..found }
    }

    /// Why the path of a file may be another one than it says, if it may.
    fn on_the_way(&self, file: &Old) -> Option<String> {
        let error = open_with_no_link(&file.place, &file.path.path).err()?;
        Some(match error.raw_os_error() {
            Some(libc::ELOOP) => {
                let mut way: Vec<&Path> =
                    file.at.ancestors().take_while(|at| *at != file.place).filter(|at| at.is_symlink()).collect();
                format!(
                    "{} is a symbolic link",
                    way.pop().map_or_else(|| "a part of its path".to_owned(), |at| self.shown(at))
                )
            }
            Some(libc::EXDEV) => "something is mounted on the way to it".to_owned(),
            // An older kernel has no such call, and a sandbox can refuse it.
            _ => format!("this kernel can't tell whether a link is on the way to it ({error})"),
        })
    }
}

/// Opens this path below this directory, and fails where a link or a mount is on the way, or at the end.
#[cfg(target_os = "linux")]
fn open_with_no_link(dir: &Path, path: &str) -> std::io::Result<()> {
    use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
    let (dir, path) = (File::open(dir)?, std::ffi::CString::new(path)?);
    // SAFETY: it is numbers alone, and each may be 0.
    let mut how: libc::open_how = unsafe { std::mem::zeroed() };
    how.flags = u64::from((libc::O_PATH | libc::O_CLOEXEC).unsigned_abs());
    how.resolve = libc::RESOLVE_NO_SYMLINKS | libc::RESOLVE_NO_XDEV;
    // SAFETY: the kernel reads the path up to its end, and as much of `how` as it is told.
    let opened = unsafe {
        libc::syscall(libc::SYS_openat2, dir.as_raw_fd(), path.as_ptr(), &raw const how, size_of::<libc::open_how>())
    };
    match i32::try_from(opened) {
        // SAFETY: the call gave it, and nobody else has it.
        Ok(opened) if opened >= 0 => {
            drop(unsafe { OwnedFd::from_raw_fd(opened) });
            Ok(())
        }
        _ => Err(std::io::Error::last_os_error()),
    }
}

#[cfg(not(target_os = "linux"))]
fn open_with_no_link(_: &Path, _: &str) -> std::io::Result<()> {
    Err(std::io::Error::from_raw_os_error(libc::ENOSYS))
}
