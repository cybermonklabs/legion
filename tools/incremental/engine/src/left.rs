//! The files that results of a unit left in the project, of which those go that nobody has any more.
//!
//! One place can have several paths: one goes through a link or a mount, or has another case where the file system takes both
//! for the same. So this compares the place itself, which is a name in a directory, and the directory by its number. An output
//! that is a directory is each file that its list names. Several names of one file are several places.

use crate::message::Kept;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::fs;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

/// Device and inode.
type Number = (u64, u64);

/// A file that a result left.
struct File {
    at: PathBuf,
    /// The name of the output.
    output: String,
    content: String,
    /// Its path without a link on the way.
    real: PathBuf,
    /// Whether somebody has it.
    stays: bool,
}

/// Files that results left, each once.
#[derive(Default)]
pub struct Left {
    files: Vec<File>,
    /// The files in each directory with each name in lower case, in which two names are the same for each file system that
    /// takes them so.
    by_place: HashMap<(Number, String), Vec<usize>>,
    /// Those names.
    names: HashSet<String>,
    /// The number of each directory that was looked at. So this is for one moment, in which nothing is written.
    dirs: HashMap<PathBuf, Option<Number>>,
}

fn number(there: &fs::Metadata) -> Number {
    (there.dev(), there.ino())
}

fn lower_name(path: &Path) -> Option<String> {
    Some(path.file_name()?.to_string_lossy().to_lowercase())
}

/// Whether these are two names of one file that differ in case alone, where the file system has no more than one of them.
fn is_same_file(one: &Path, other: &Path) -> bool {
    let of = |path: &Path| fs::symlink_metadata(path).ok().map(|there| number(&there));
    of(one).is_some() && of(one) == of(other)
}

impl Left {
    /// Adds this file, which is there with this content. One of which nobody can tell where it is stays.
    pub fn add(&mut self, at: PathBuf, output: &str, content: &str) {
        let (Some(dir), Some(name), Some(lower)) = (at.parent(), at.file_name(), lower_name(&at)) else { return };
        let (Some(number), Ok(real)) = (self.dir(dir), fs::canonicalize(dir)) else { return };
        self.names.insert(lower.clone());
        let same = self.by_place.entry((number, lower)).or_default();
        if same.iter().any(|place| self.files[*place].at.file_name() == Some(name)) {
            return;
        }
        same.push(self.files.len());
        let real = real.join(name);
        let (output, content) = (output.to_owned(), content.to_owned());
        self.files.push(File { at, output, content, real, stays: false });
    }

    fn dir(&mut self, dir: &Path) -> Option<Number> {
        if let Some(known) = self.dirs.get(dir) {
            return *known;
        }
        let found = fs::metadata(dir).ok().filter(fs::Metadata::is_dir).map(|there| number(&there));
        self.dirs.insert(dir.to_owned(), found);
        found
    }

    /// Whether nothing is left that nobody has.
    pub fn is_empty(&self) -> bool {
        self.files.iter().all(|file| file.stays)
    }

    /// Whether one of these files can be at this path, by the name alone.
    pub fn has_name_of(&self, path: &Path) -> bool {
        lower_name(path).is_some_and(|name| self.names.contains(&name))
    }

    /// Somebody has what is at this path, or only where it has this content.
    pub fn keep(&mut self, path: &Path, content: Option<&str>) {
        let Some(name) = lower_name(path).filter(|name| self.names.contains(name)) else { return };
        let Some(dir) = path.parent().and_then(|dir| self.dir(dir)) else { return };
        for place in self.by_place.get(&(dir, name)).into_iter().flatten() {
            let file = &mut self.files[*place];
            if content.is_none_or(|content| content == file.content) {
                file.stays |= file.at.file_name() == path.file_name() || is_same_file(&file.at, path);
            }
        }
    }

    /// Somebody has all that is in this directory, which is named without a link.
    pub fn keep_below(&mut self, dir: &Path) {
        self.files.iter_mut().filter(|file| file.real.starts_with(dir)).for_each(|file| file.stays = true);
    }

    /// Keeps each file of whose path this says yes.
    pub fn keep_where(&mut self, mut has: impl FnMut(&Path) -> bool) {
        self.files.iter_mut().filter(|file| !file.stays).for_each(|file| file.stays = has(&file.at));
    }

    /// The units that can have one of the files that nobody has by now.
    pub fn may_have<'o>(&self, others: &'o Others) -> BTreeSet<&'o str> {
        let open = self.files.iter().filter(|file| !file.stays);
        let units = open.flat_map(|file| {
            let by_name = lower_name(&file.at).and_then(|name| others.by_name.get(&name));
            let in_dir = file.real.ancestors().skip(1).filter_map(|dir| others.dirs.get(dir));
            by_name.into_iter().chain(in_dir).flatten()
        });
        units.map(|unit| others.units[*unit].as_str()).collect()
    }

    /// The files that nobody has, in the order of their paths, each with the name of its output.
    pub fn goes(self) -> BTreeMap<PathBuf, String> {
        self.files.into_iter().filter(|file| !file.stays).map(|file| (file.at, file.output)).collect()
    }
}

/// Which units have outputs with which names, by all results that the store has.
#[derive(Default)]
pub struct Others {
    units: Vec<String>,
    places: HashMap<String, usize>,
    /// The units with a file of this name in lower case.
    by_name: HashMap<String, Vec<usize>>,
    /// The units with this whole directory, which is named without a link.
    dirs: HashMap<PathBuf, Vec<usize>>,
}

impl Others {
    /// Notes the outputs of a result of this unit. `dir_at` says where an output is that is a directory, and `None` of each
    /// other one.
    pub fn add(
        &mut self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        mut dir_at: impl FnMut(&Kept) -> Option<PathBuf>,
    ) {
        let place = self.places.get(unit).copied().unwrap_or_else(|| {
            self.units.push(unit.to_owned());
            self.places.insert(unit.to_owned(), self.units.len() - 1);
            self.units.len() - 1
        });
        for kept in outputs.values() {
            let Kept::Path(path, _) = kept else { continue };
            let units = match dir_at(kept) {
                Some(dir) => self.dirs.entry(dir).or_default(),
                None => match lower_name(Path::new(&path.path)) {
                    Some(name) => self.by_name.entry(name).or_default(),
                    None => continue,
                },
            };
            if units.last() != Some(&place) {
                units.push(place);
            }
        }
    }
}
