//! The places in which work is done. The first is the root of the project, which the client names. A plug-in can name others,
//! each a directory below the root.
//!
//! A result says what is at which path below a place, and not where the place was. So it can be used where the place is
//! another directory: in another checkout, or after a setting of the project moved it. That is right only for what does not
//! know where it is. Where a unit knows it, which one of its questions or the bytes of an output show, the place is one
//! more question of the unit: [`Question::Place`].

use crate::message::Question;
use crate::{Error, Result};
use memchr::memmem::Finder;
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fmt::{self, Display};
use std::fs;
use std::path::{Component, Path, PathBuf};
use std::sync::{Arc, OnceLock};

/// The name of the first place.
pub const ROOT: &str = "";

/// A path below a place: `"path"` below the root, and `["place", "path"]` below another one.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(from = "Written", into = "Written")]
pub struct Below {
    /// The name of the place.
    pub place: String,
    /// The path below it.
    pub path: String,
}

#[derive(Serialize, Deserialize)]
#[serde(untagged)]
enum Written {
    Root(String),
    In(String, String),
}

impl From<Written> for Below {
    fn from(written: Written) -> Self {
        match written {
            Written::Root(path) => Self { place: ROOT.to_owned(), path },
            Written::In(place, path) => Self { place, path },
        }
    }
}

impl From<Below> for Written {
    fn from(below: Below) -> Self {
        if below.place == ROOT { Self::Root(below.path) } else { Self::In(below.place, below.path) }
    }
}

impl From<&str> for Below {
    fn from(path: &str) -> Self {
        Self { place: ROOT.to_owned(), path: path.to_owned() }
    }
}

impl Display for Below {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        if self.place == ROOT { write!(to, "{}", self.path) } else { write!(to, "{} in {}", self.path, self.place) }
    }
}

/// Where each place is.
#[derive(Clone, Debug)]
pub struct Places {
    at: BTreeMap<String, PathBuf>,
    /// What each [`Places::search`] looks for. It is made once, since a plug-in can name dozens of places, and an answer for each unit
    /// of a large project is looked through.
    sought: OnceLock<Arc<[Sought]>>,
}

/// The location of a place, for a search.
#[derive(Debug)]
struct Sought {
    name: String,
    location: Finder<'static>,
}

impl Places {
    /// The root alone.
    pub fn new(root: PathBuf) -> Self {
        Self { at: BTreeMap::from([(ROOT.to_owned(), root)]), sought: OnceLock::new() }
    }

    /// The root.
    pub fn root(&self) -> &Path {
        &self.at[ROOT]
    }

    /// Whether no place is named beside the root.
    pub fn only_root(&self) -> bool {
        self.at.len() == 1
    }

    /// Takes the places that a plug-in names, by their paths from the root.
    pub fn name(&mut self, named: BTreeMap<String, String>) -> Result<()> {
        for (name, path) in named {
            if name == ROOT || name.contains('\0') {
                return Err(Error::new(format!("the plug-in names a place {name:?}, which is no name")));
            }
            if !is_below(self.root(), &path) {
                return Err(Error::new(format!("the place {name} is at {path:?}, which is no path below the project")));
            }
            let at = lexical(&self.root().join(path));
            self.at.insert(name, at);
        }
        self.sought = OnceLock::new();
        Ok(())
    }

    /// Where the place of this name is, if somebody names it.
    pub fn of(&self, name: &str) -> Option<&Path> {
        self.at.get(name).map(PathBuf::as_path)
    }

    /// Where this is now, or `None` where nobody names its place.
    pub fn at(&self, below: &Below) -> Option<PathBuf> {
        Some(self.at.get(&below.place)?.join(&below.path))
    }

    /// Whether this names something below its place, so that an output there can be replaced and nothing else goes with it.
    pub fn is_below(&self, below: &Below) -> bool {
        self.at.get(&below.place).is_some_and(|place| is_below(place, &below.path))
    }

    /// The same with a path that holds wherever the place is.
    pub fn relative(&self, below: &Below) -> Below {
        let path = self.at.get(&below.place).and_then(|place| Path::new(&below.path).strip_prefix(place).ok());
        let path = path.and_then(Path::to_str).unwrap_or(&below.path);
        Below { place: below.place.clone(), path: path.to_owned() }
    }

    /// Where a place is, as one who knows it would say it: the root by its whole path, and another one by its path from
    /// there, which is also the end of its whole path.
    pub fn location(&self, name: &str) -> Option<String> {
        let place = self.at.get(name)?;
        let place = if name == ROOT { place } else { place.strip_prefix(self.root()).unwrap_or(place) };
        Some(place.to_string_lossy().into_owned())
    }

    /// The location of each place beside the root, by the name of the place.
    pub fn locations(&self) -> Vec<(String, String)> {
        let others = self.at.keys().filter(|name| *name != ROOT);
        others.filter_map(|name| Some((name.clone(), self.location(name)?))).collect()
    }

    /// The places whose location these questions name. A question about a path below the root says where the root is only
    /// if it has the whole path. A whole path names a place also where it reaches it by a link, as its real parent shows.
    pub fn named_by<'q>(&self, questions: impl IntoIterator<Item = &'q Question>) -> BTreeSet<String> {
        let mut real: HashMap<PathBuf, Option<PathBuf>> = HashMap::new();
        let mut named = BTreeSet::new();
        for question in questions {
            let (Question::File(path)
            | Question::Link(path)
            | Question::Dir(path)
            | Question::DirWithout(path, _)
            | Question::OthersIn(path, _)
            | Question::May(path, _)
            | Question::Tree(path)) = question
            else {
                continue;
            };
            let is_whole = Path::new(path).is_absolute();
            let path = lexical(&self.root().join(path));
            let mut name = |path: &Path| {
                let is_named =
                    |(name, place): &(&String, &PathBuf)| (is_whole || *name != ROOT) && path.starts_with(place);
                named.extend(self.at.iter().filter(is_named).map(|(name, _)| name.clone()));
            };
            name(&path);
            if let Some(parent) = path.parent().filter(|_| is_whole) {
                let real =
                    real.entry(parent.to_owned()).or_insert_with(|| real_path(parent).filter(|real| real != parent));
                if let Some(real) = real {
                    name(&real.join(path.strip_prefix(parent).unwrap_or(&path)));
                }
            }
        }
        named
    }

    /// A search for the locations of all places. A short one is found in much that does not mean it, and its units then run
    /// again after a move, which is right and only takes longer.
    pub fn search(&self) -> Search {
        let finder = |name: &str| Some(Finder::new(&self.location(name)?).into_owned());
        let sought = |name: &String| Some(Sought { name: name.clone(), location: finder(name)? });
        let sought = self.sought.get_or_init(|| self.at.keys().filter_map(sought).collect()).clone();
        let longest = sought.iter().map(|one| one.location.needle().len()).max().unwrap_or_default();
        Search { sought, longest, ..Search::nothing() }
    }
}

/// Finds which places some bytes name. They can come in parts.
pub struct Search {
    sought: Arc<[Sought]>,
    found: BTreeSet<String>,
    longest: usize,
    /// The end of the last part, which can hold the begin of a text.
    end: Vec<u8>,
}

impl Search {
    /// A search for nothing.
    pub fn nothing() -> Self {
        Self { sought: Arc::default(), found: BTreeSet::new(), longest: 0, end: Vec::new() }
    }

    /// Begins with other bytes.
    pub fn begin(&mut self) {
        self.end.clear();
    }

    /// Looks at the next part.
    pub fn part(&mut self, bytes: &[u8]) {
        let over = self.longest.saturating_sub(1);
        // Where nothing was before these bytes, all of them say as much as their begin.
        let is_first = self.end.is_empty();
        self.end.extend_from_slice(&bytes[..bytes.len().min(over)]);
        for Sought { name, location } in &*self.sought {
            let is_there = |bytes: &[u8]| location.find(bytes).is_some();
            if !self.found.contains(name) && (is_there(bytes) || !is_first && is_there(&self.end)) {
                self.found.insert(name.clone());
            }
        }
        if bytes.len() > over {
            self.end.clear();
            self.end.extend_from_slice(&bytes[bytes.len() - over..]);
        } else {
            self.end.drain(..self.end.len().saturating_sub(over));
        }
    }

    /// Looks at these bytes alone.
    pub fn whole(&mut self, bytes: &[u8]) {
        self.begin();
        self.part(bytes);
    }

    /// The places that were named.
    pub fn found(self) -> BTreeSet<String> {
        self.found
    }
}

fn is_below(place: &Path, path: &str) -> bool {
    let path = Path::new(path);
    let path = if path.is_absolute() { path.strip_prefix(place).unwrap_or(Path::new("..")) } else { path };
    let mut parts = path.components().filter(|part| *part != Component::CurDir).peekable();
    parts.peek().is_some() && parts.all(|part| matches!(part, Component::Normal(_)))
}

/// A path with no link in it, as far as it is there: the rest of it stays as it is.
fn real_path(path: &Path) -> Option<PathBuf> {
    path.ancestors().find_map(|at| Some(fs::canonicalize(at).ok()?.join(path.strip_prefix(at).ok()?)))
}

/// A path without `.` and `..`, by its text alone.
pub fn lexical(path: &Path) -> PathBuf {
    let mut to = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => drop(to.pop()),
            part => to.push(part),
        }
    }
    to
}

#[cfg(test)]
mod tests {
    use super::*;

    fn places() -> Places {
        let mut places = Places::new(PathBuf::from("/work/a"));
        places.name(BTreeMap::from([("lib".to_owned(), "build/lib".to_owned())])).unwrap();
        places
    }

    #[test]
    fn a_short_path_is_looked_for_too() {
        let mut places = Places::new(PathBuf::from("/"));
        places.name(BTreeMap::from([("o".to_owned(), "o".to_owned())])).unwrap();
        let mut search = places.search();
        search.whole(b"in o/");
        assert_eq!(search.found(), BTreeSet::from([ROOT.to_owned(), "o".to_owned()]));
    }

    #[test]
    fn a_location_is_found_wherever_the_bytes_are_cut() {
        let bytes = b"it is at /work/a/build/lib/x";
        for cut in 0..=bytes.len() {
            let mut search = places().search();
            search.part(&bytes[..cut]);
            search.part(&bytes[cut..]);
            assert_eq!(search.found(), BTreeSet::from([ROOT.to_owned(), "lib".to_owned()]), "cut at {cut}");
        }
        let mut search = places().search();
        bytes.iter().for_each(|byte| search.part(&[*byte]));
        assert_eq!(search.found().len(), 2);
    }

    #[test]
    fn what_searches_look_for_is_made_once_until_a_place_is_named() {
        let mut places = Places::new(PathBuf::from("/work/a"));
        let first = places.search();
        assert!(Arc::ptr_eq(&first.sought, &places.search().sought));
        places.name(BTreeMap::from([("lib".to_owned(), "build/lib".to_owned())])).unwrap();
        let mut search = places.search();
        assert!(!Arc::ptr_eq(&first.sought, &search.sought));
        search.whole(b"build/lib/x");
        assert_eq!(search.found(), BTreeSet::from(["lib".to_owned()]));
    }

    #[test]
    fn two_files_hold_no_location_together() {
        let mut search = places().search();
        search.whole(b"build/");
        search.whole(b"lib");
        assert_eq!(search.found(), BTreeSet::new());
    }

    #[test]
    fn a_question_names_the_place_in_which_its_path_is() {
        let places = places();
        let named = |question: Question| places.named_by([&question]).into_iter().collect::<Vec<_>>();
        assert_eq!(named(Question::File("build/lib/x".to_owned())), ["lib"]);
        assert_eq!(named(Question::Dir("build/../build/lib".to_owned())), ["lib"]);
        assert_eq!(named(Question::Link("/work/a/build/lib/x".to_owned())), [ROOT, "lib"]);
        assert_eq!(named(Question::File("/work/a/in".to_owned())), [ROOT]);
        assert_eq!(named(Question::File("build/library".to_owned())), [""; 0]);
        assert_eq!(named(Question::Dir("build".to_owned())), [""; 0]);
        assert_eq!(named(Question::Variable("build/lib".to_owned())), [""; 0]);
    }
}
