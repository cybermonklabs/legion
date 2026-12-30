//! The files that results of a unit left in the project, of which those go that nobody has any more.
//!
//! No path says whose a file is: it can go through a link or a mount, and a link comes and goes. So each output that can be that
//! file, which is one with the same content, is looked for at its path, and what is there now is compared by its number.

use crate::foreseen::Entry;
use crate::message::Kept;
use crate::place::Places;
use crate::store::Store;
use crate::world::{self, Kind};
use std::collections::{HashMap, HashSet};
use std::fs::{self, Metadata};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

/// Device and inode.
type Number = (u64, u64);

fn number(there: &Metadata) -> Number {
    (there.dev(), there.ino())
}

/// The file or the link that is at a path, whichever path that is.
///
/// One file can have several names, as where a host checks out by hard links. Then each of them is another one, which its
/// directory and its name say: that in lower case, as the file system can take two of them for the same.
#[derive(PartialEq, Eq, Hash)]
struct Place(Number, Option<(Number, String)>);

impl Place {
    fn of(path: &Path) -> Option<(Self, bool)> {
        let there = fs::symlink_metadata(path).ok()?;
        let name = if there.nlink() > 1 && !there.is_dir() {
            let dir = fs::metadata(path.parent()?).ok()?;
            Some((number(&dir), path.file_name()?.to_string_lossy().to_lowercase()))
        } else {
            None
        };
        Some((Self(number(&there), name), there.is_symlink()))
    }
}

/// A file that a result left.
pub struct File {
    /// Its path.
    pub at: PathBuf,
    /// The unit whose result it was.
    pub unit: String,
    /// The name of the output.
    pub output: String,
    content: String,
    /// Its path without a link on the way.
    real: PathBuf,
    /// Whether somebody has it.
    stays: bool,
}

/// Files that results left, each once. It is for one moment, in which nothing is written.
#[derive(Default)]
pub struct Left {
    files: HashMap<Place, File>,
    contents: HashSet<String>,
    /// Each directory above one of them, by its path without a link and by its number.
    above: HashSet<PathBuf>,
    numbers: HashSet<Number>,
}

impl Left {
    /// Adds this file, which is there with this content. One of which nobody can tell what it is stays.
    pub fn add(&mut self, at: PathBuf, unit: &str, output: &str, content: &str) {
        let (Some(dir), Some(name), Some((place, _))) = (at.parent(), at.file_name(), Place::of(&at)) else { return };
        let Ok(dir) = fs::canonicalize(dir) else { return };
        for above in dir.ancestors() {
            if !self.above.insert(above.to_owned()) {
                break;
            }
            self.numbers.extend(fs::metadata(above).as_ref().map(number));
        }
        self.contents.insert(content.to_owned());
        let real = dir.join(name);
        let (unit, output, content) = (unit.to_owned(), output.to_owned(), content.to_owned());
        self.files.entry(place).or_insert(File { at, unit, output, content, real, stays: false });
    }

    /// Whether nothing is left.
    pub fn is_empty(&self) -> bool {
        self.files.is_empty()
    }

    /// Somebody has these outputs.
    pub fn keep<'k>(&mut self, outputs: impl IntoIterator<Item = &'k Kept>, places: &Places, store: &Store) {
        for kept in outputs {
            let Kept::Path(path, content) = kept else { continue };
            let is_dir = world::kind_of(content).0 == Kind::Tree;
            if !is_dir && !self.contents.contains(content) {
                continue;
            }
            let Some(at) = places.at(path) else { continue };
            if !is_dir {
                self.keep_at(&at, content);
                continue;
            }
            // Many units can have a directory, and its list is a file of the store.
            if !fs::metadata(&at).is_ok_and(|there| self.numbers.contains(&number(&there))) {
                continue;
            }
            // What is in a directory beside what its list names is somebody else's.
            let Ok(Some(entries)) = store.entries(content) else {
                let dir = fs::canonicalize(&at).unwrap_or(at);
                self.files.values_mut().filter(|file| file.real.starts_with(&dir)).for_each(|file| file.stays = true);
                continue;
            };
            for (below, entry) in entries {
                let content = match entry {
                    Entry::File(content) => content,
                    Entry::Link(to) => world::link_content(&to),
                    Entry::Tree(..) | Entry::Gone => continue,
                };
                if self.contents.contains(&content) {
                    self.keep_at(&at.join(below), &content);
                }
            }
        }
    }

    /// Somebody has what is at this path, where it is as this content: a link as well as the file to which it leads.
    fn keep_at(&mut self, path: &Path, content: &str) {
        let Some((place, is_link)) = Place::of(path) else { return };
        let to = if is_link { fs::canonicalize(path).ok().and_then(|to| Place::of(&to)) } else { None };
        for place in [Some(place), to.map(|(to, _)| to)].into_iter().flatten() {
            if let Some(file) = self.files.get_mut(&place).filter(|file| file.content == content) {
                file.stays = true;
            }
        }
    }

    /// The files that nobody has, in the order of their paths.
    pub fn goes(self) -> Vec<File> {
        let mut goes: Vec<File> = self.files.into_values().filter(|file| !file.stays).collect();
        goes.sort_by(|one, other| one.at.cmp(&other.at));
        goes
    }
}
