//! The symbolic links on the way to an output that is put back, and what is at their end. The engine writes through a link only where
//! that costs nobody a file ([`crate::engine::Engine::stopped_by_a_link`]).

use crate::foreseen::Entry;
use crate::message::Kept;
use crate::place::Below;
use crate::store::Store;
use crate::world::{self, Kind, Object};
use std::collections::{HashMap, HashSet};
use std::ffi::OsString;
use std::fs;
use std::hash::{BuildHasher, RandomState};
use std::io::{self, ErrorKind};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

/// A link on the way to a path.
#[derive(Debug)]
pub struct Link {
    /// Where it is, with no link on the way to it.
    pub at: PathBuf,
    /// Its text, as a record has it ([`world::link_content`]).
    pub content: String,
    /// When the link itself changed last, in milliseconds since 1970: a program can't set that back. A copy of a project has new ones.
    /// `None` where the file system gives no time.
    pub changed: Option<u64>,
}

impl Link {
    /// Where it leads, by its text.
    pub fn to(&self) -> String {
        String::from_utf8_lossy(&world::link_target(&self.content).unwrap_or_default()).into_owned()
    }

    /// Whether it was there `before` a run began that is known to have begun then. What nobody can compare is not older.
    pub fn is_older(&self, began: Option<u64>, before: u64) -> bool {
        self.changed.zip(began).is_some_and(|(changed, began)| changed.saturating_add(before) < began)
    }
}

/// Each link on the way from this directory to this path below it, and links to which these lead, with where the path is without them. A link
/// at the path itself is not on the way.
pub fn on_the_way(from: &Path, to: &Path) -> io::Result<(Vec<Link>, PathBuf)> {
    let (Ok(below), Some(name)) = (to.strip_prefix(from), to.file_name()) else {
        return Err(ErrorKind::InvalidInput.into());
    };
    let parts = |path: &Path| path.iter().rev().map(OsString::from).collect::<Vec<_>>();
    let (mut at, mut ahead) = (fs::canonicalize(from)?, parts(below.parent().unwrap_or(Path::new(""))));
    let mut links = Vec::new();
    while let Some(part) = ahead.pop() {
        match part.as_bytes() {
            b"." => continue,
            b".." => {
                at.pop();
                continue;
            }
            // A link can lead to a path from the root of the file system.
            _ => at.push(part),
        }
        let there = match fs::symlink_metadata(&at) {
            Err(error) if error.kind() == ErrorKind::NotFound => continue,
            there => there?,
        };
        if !there.is_symlink() {
            continue;
        }
        // The system follows no more than these.
        if links.len() == 40 {
            return Err(io::Error::from_raw_os_error(libc::ELOOP));
        }
        let to = fs::read_link(&at)?;
        let changed = there.ctime().checked_mul(1000).map(|time| time + there.ctime_nsec() / 1_000_000);
        links.push(Link {
            at: at.clone(),
            content: world::link_content(to.as_os_str().as_bytes()),
            changed: changed.and_then(|time| u64::try_from(time).ok()).filter(|time| *time > 0),
        });
        at.pop();
        ahead.extend(parts(&to));
    }
    Ok((links, at.join(name)))
}

/// The outputs in the store that a link on the way can be, by what they are: nearly none is a link or a directory.
#[derive(Default)]
pub struct Had {
    /// [`Store::changes_of_links`] when this was made.
    pub changes: u64,
    links: HashMap<String, Vec<One>>,
    /// By the names of the directories.
    trees: HashMap<OsString, Vec<One>>,
}

/// An output of a result.
pub struct One {
    pub unit: String,
    pub path: Below,
    pub content: String,
    /// When its run began, at the latest, where that is known ([`Store::began`]).
    pub began: Option<u64>,
}

impl Had {
    /// Those of all results that this store has.
    pub fn of(store: &Store) -> Self {
        let mut had = Self { changes: store.changes_of_links(), ..Self::default() };
        store.each_result(|unit, outputs, began| {
            for kept in outputs.values() {
                let Kept::Path(path, content) = kept else { continue };
                let all = match world::kind_of(content).0 {
                    Kind::Link => had.links.entry(content.clone()).or_default(),
                    Kind::Tree => {
                        had.trees.entry(Path::new(&path.path).file_name().unwrap_or_default().to_owned()).or_default()
                    }
                    _ => continue,
                };
                all.push(One { unit: unit.to_owned(), path: path.clone(), content: content.clone(), began: began() });
            }
        });
        had
    }

    /// Those that are this link, or a directory that has it, each with where the link is in it. `is` says whether an output is at a path.
    pub fn with<'h>(
        &'h self,
        link: &'h Link,
        store: &'h Store,
        is: impl Fn(&Below, &Path) -> bool + Copy + 'h,
    ) -> impl Iterator<Item = &'h One> {
        let links = self.links.get(&link.content).into_iter().flatten().filter(move |one| is(&one.path, &link.at));
        let above = link.at.ancestors().skip(1);
        let trees = above.flat_map(move |above| {
            let all = above.file_name().and_then(|name| self.trees.get(name)).into_iter().flatten();
            all.filter(move |one| is(&one.path, above) && has_link(store, &one.content, above, link))
        });
        links.chain(trees)
    }
}

/// Whether the directory with this content, which is at this path, has this link.
fn has_link(store: &Store, content: &str, at: &Path, link: &Link) -> bool {
    link.at.strip_prefix(at).is_ok_and(|below| has_in(store, content, below, &link.content))
}

/// Whether the directory with this content has a file or a link with that content at this path in it.
fn has_in(store: &Store, dir: &str, below: &Path, content: &str) -> bool {
    let entries = store.entries(dir).ok().flatten().into_iter().flatten();
    entries.into_iter().any(|(path, entry)| {
        path == below
            && match entry {
                Entry::File(is) => bare(&is) == content,
                Entry::Link(to) => world::link_content(&to) == content,
                Entry::Tree(..) | Entry::Gone => false,
            }
    })
}

/// Whether this output is a link or a directory.
pub fn is_link_or_tree(kept: &Kept) -> bool {
    matches!(kept, Kept::Path(_, content) if matches!(world::kind_of(content).0, Kind::Link | Kind::Tree))
}

/// The contents that results had as outputs by themselves, each as a number: another one can have the same, so this says for certain only
/// that none had one. To look for a file of somebody's among all results takes long, and he can have thousands.
pub struct Contents {
    /// [`Store::changes`] when this was made.
    pub changes: u64,
    all: HashSet<u64>,
    numbers: RandomState,
}

impl Contents {
    /// Those of all results that this store has.
    pub fn of(store: &Store) -> Self {
        let (mut all, numbers) = (HashSet::new(), RandomState::new());
        store.each_result(|_, outputs, _| {
            let contents = outputs.values().filter_map(|kept| match kept {
                Kept::Path(_, content) => Some(numbers.hash_one(bare(content))),
                Kept::Text(_) => None,
            });
            all.extend(contents);
        });
        Self { changes: store.changes(), all, numbers }
    }

    fn can_have(&self, content: &str) -> bool {
        self.all.contains(&self.numbers.hash_one(content))
    }
}

/// Whether a result had a file or a link with this content at this path, or in a directory above it that it had as a whole. The store has
/// it then. `is` says whether an output is at a path. Only where a result had this content somewhere, this looks at the outputs of all.
pub fn had_there(
    store: &Store,
    (had, contents): (&Had, &Contents),
    at: &Path,
    content: &str,
    is: impl Fn(&Below, &Path) -> bool,
) -> bool {
    let in_a_whole = |above: &Path| {
        let all = above.file_name().and_then(|name| had.trees.get(name)).into_iter().flatten();
        let below = at.strip_prefix(above).unwrap_or(at);
        all.into_iter().any(|one| is(&one.path, above) && has_in(store, &one.content, below, content))
    };
    if at.ancestors().skip(1).any(in_a_whole) {
        return true;
    }
    let is_it = |kept: &Kept| matches!(kept, Kept::Path(path, one) if bare(one) == content && is(path, at));
    let mut is_there = false;
    if contents.can_have(content) {
        store.each_result(|_, outputs, _| is_there = is_there || outputs.values().any(is_it));
    }
    is_there
}

/// The first symbolic link on the way from this directory to this path, or at the path itself, that a result had: as an output with
/// that name and text, or in a directory that it had as a whole. Writing through it can write over a file of somebody, as the engine
/// can't tell where it led when a unit made it. Without the places of a project, an output counts at each path that ends with its own.
pub fn left_on_the_way(store: &Store, from: &Path, to: &Path) -> io::Result<Option<Link>> {
    let (links, _) = on_the_way(from, &to.join("_"))?;
    if links.is_empty() {
        return Ok(None);
    }
    let had = Had::of(store);
    let is = |path: &Below, at: &Path| at.ends_with(&path.path);
    Ok(links.into_iter().find(|link| had.with(link, store, is).next().is_some()))
}

/// What results of a unit had at a path and below it, by the paths from there: the empty one is the path itself.
#[derive(Default)]
pub struct Known {
    all: HashMap<PathBuf, HashSet<String>>,
    /// The directories of which the lists were read.
    read: HashSet<(String, String)>,
}

impl Known {
    /// Adds this output, if it is at this path, in it or above it.
    pub fn add(&mut self, store: &Store, path: &Below, kept: &Kept) {
        let Kept::Path(here, content) = kept else { return };
        let (here_at, at) = (Path::new(&here.path), Path::new(&path.path));
        if here.place != path.place || !here_at.starts_with(at) && !at.starts_with(here_at) {
            return;
        }
        let mut note = |below: &Path, content: &str| {
            if let Ok(below) = here_at.join(below).components().collect::<PathBuf>().strip_prefix(at) {
                self.all.entry(below.to_owned()).or_default().insert(bare(content).to_owned());
            }
        };
        if world::kind_of(content).0 != Kind::Tree {
            note(Path::new(""), content);
            return;
        }
        if !self.read.insert((here.path.clone(), content.clone())) {
            return;
        }
        for (below, entry) in store.entries(content).ok().flatten().into_iter().flatten() {
            match entry {
                Entry::File(content) => note(&below, &content),
                Entry::Link(to) => note(&below, &world::link_content(&to)),
                Entry::Tree(..) | Entry::Gone => {}
            }
        }
    }

    /// The first file or link at this path or below it that no result had there with this content, if there is one. It reads all of them
    /// anew. A directory in which nothing is costs nobody anything, nor does a link that `is_copy`: the host has the content elsewhere.
    /// `other_had` says whether a result of another unit had this content at a path, which takes longer to find.
    pub fn first_other(
        &self,
        at: &Path,
        is_copy: &dyn Fn(&Path) -> bool,
        other_had: &dyn Fn(&Path, &str) -> bool,
    ) -> Result<Option<PathBuf>, (PathBuf, io::Error)> {
        self.other(at, Path::new(""), is_copy, other_had)
    }

    fn other(
        &self,
        at: &Path,
        below: &Path,
        is_copy: &dyn Fn(&Path) -> bool,
        other_had: &dyn Fn(&Path, &str) -> bool,
    ) -> Result<Option<PathBuf>, (PathBuf, io::Error)> {
        let of = |error| (at.to_owned(), error);
        let there = match fs::symlink_metadata(at) {
            Err(error) if matches!(error.kind(), ErrorKind::NotFound | ErrorKind::NotADirectory) => return Ok(None),
            there => there.map_err(of)?,
        };
        if there.is_dir() {
            let mut names = fs::read_dir(at)
                .and_then(|all| all.map(|entry| entry.map(|entry| entry.file_name())).collect::<io::Result<Vec<_>>>())
                .map_err(of)?;
            names.sort_unstable();
            for name in names {
                if let Some(other) = self.other(&at.join(&name), &below.join(&name), is_copy, other_had)? {
                    return Ok(Some(other));
                }
            }
            return Ok(None);
        }
        if there.is_symlink() && is_copy(at) {
            return Ok(None);
        }
        let content = if there.is_symlink() {
            world::link_content(fs::read_link(at).map_err(of)?.as_os_str().as_bytes())
        } else if there.is_file() {
            Object::File(at).digest().map_err(of)?
        } else {
            return Ok(Some(at.to_owned()));
        };
        let had = self.all.get(below).is_some_and(|had| had.contains(&content)) || other_had(at, &content);
        Ok((!had).then(|| at.to_owned()))
    }
}

/// A content without whether the file is a program.
fn bare(content: &str) -> &str {
    world::kind_of(content).1
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::message::{Answer, Complete, Ended, Question};
    use crate::store::{Maker, Record};
    use std::rc::Rc;

    /// Results come while a store is open. The list of links and directories is an old one only after one with such an output, and that of
    /// the contents after each. A list that is made then has what came.
    #[test]
    fn a_list_of_what_results_had_is_old_as_soon_as_one_comes_that_it_lacks() {
        let dir = std::env::temp_dir().join(format!("incremental-had-{}", std::process::id()));
        let mut store = Store::open(&dir).unwrap();
        let first = [Question::MayKeep("a".to_owned()), Question::Asks("a".to_owned())];
        let first: Rc<[_]> = first.map(|question| store.facts.note(question, Answer::Absent)).into();
        let maker = Rc::new(Maker::default());
        let (link, tree) = (world::link_content(b"../keep"), format!("tree {}", "2".repeat(64)));
        for (content, is_listed) in [("1".repeat(64), false), (link.clone(), true), (tree, true)] {
            let (had, contents) = (Had::of(&store), Contents::of(&store));
            assert!(!contents.can_have(bare(&content)), "{content}");
            let record = Record {
                id: String::new(),
                of: None,
                unit: "a".to_owned(),
                maker: maker.clone(),
                at_ms: 0,
                standpoint: None,
                under: 0,
                took_ms: 0,
                ended: Ended::Done,
                complete: Complete::Yes,
                observed_by: None,
                outputs: [("out/d".to_owned(), Kept::Path("out/d".into(), content.clone()))].into(),
                notes: vec![first.clone()],
                sees: None,
                carried: Vec::new(),
            };
            store.write(&maker, vec![record]).unwrap();
            assert_eq!(had.changes != store.changes_of_links(), is_listed, "{content}");
            assert_ne!(contents.changes, store.changes(), "{content}");
            assert!(Contents::of(&store).can_have(bare(&content)), "{content}");
        }
        let had = Had::of(&store);
        assert_eq!((had.links[&link].len(), had.trees[&OsString::from("d")].len()), (1, 1));
        drop(store);
        fs::remove_dir_all(&dir).unwrap();
    }
}
