//! The symbolic links on the way to an output that is put back, and what is at their end. The engine writes through a link only where
//! that costs nobody a file ([`crate::engine::Engine::stopped_by_a_link`]).

use crate::foreseen::Entry;
use crate::message::Kept;
use crate::place::Below;
use crate::store::Store;
use crate::world::{self, Kind, Object};
use std::collections::{HashMap, HashSet};
use std::ffi::{CString, OsString};
use std::fs::{self, File};
use std::io::{self, ErrorKind};
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
#[cfg(any(test, not(target_os = "linux")))]
use std::path::Component;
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

/// Opens this directory below `root`, a directory that is open, if no link is on the way from there. Whatever is made in what this gives
/// is in that very directory, also where somebody puts a link in its place meanwhile.
#[cfg(target_os = "linux")]
pub fn open_without_links(root: &File, below: &Path) -> io::Result<File> {
    const RESOLVE_NO_SYMLINKS: u64 = 4;
    const RESOLVE_BENEATH: u64 = 8;
    let name = if below.as_os_str().is_empty() { Path::new(".") } else { below };
    let name = CString::new(name.as_os_str().as_bytes())?;
    // The flags, the mode and the rule: `struct open_how`.
    let flags = libc::O_PATH | libc::O_DIRECTORY | libc::O_CLOEXEC;
    let how = [u64::from(flags.cast_unsigned()), 0, RESOLVE_NO_SYMLINKS | RESOLVE_BENEATH];
    let from = root.as_raw_fd();
    let fd = unsafe { libc::syscall(libc::SYS_openat2, from, name.as_ptr(), how.as_ptr(), size_of_val(&how)) };
    let fd = i32::try_from(fd).ok().filter(|fd| *fd >= 0).ok_or_else(io::Error::last_os_error)?;
    Ok(unsafe { File::from_raw_fd(fd) })
}

/// [`open_without_links`] where the system has no `openat2`.
#[cfg(not(target_os = "linux"))]
pub fn open_without_links(root: &File, below: &Path) -> io::Result<File> {
    open_one_by_one(root, below)
}

/// Opens one directory after the other, each in the one before it and none through a link.
#[cfg(any(test, not(target_os = "linux")))]
fn open_one_by_one(root: &File, below: &Path) -> io::Result<File> {
    let mut folder = root.try_clone()?;
    for one in below.components() {
        let name = match one {
            Component::Normal(name) => CString::new(name.as_bytes())?,
            Component::CurDir => continue,
            _ => return Err(ErrorKind::InvalidInput.into()),
        };
        let flags = libc::O_RDONLY | libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_CLOEXEC;
        // SAFETY: the folder is open and the name ends with a NUL byte; both live for the whole call.
        let fd = unsafe { libc::openat(folder.as_raw_fd(), name.as_ptr(), flags) };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: the call opened it, and nobody else has it.
        folder = unsafe { File::from_raw_fd(fd) };
    }
    Ok(folder)
}

/// Makes this directory below `root`, and each above it, where it is not there and no link is on the way.
pub fn make_without_links(root: &File, below: &Path) -> io::Result<File> {
    match open_without_links(root, below) {
        Err(error) if error.kind() == ErrorKind::NotFound => {}
        opened => return opened,
    }
    let (Some(parent), Some(name)) = (below.parent(), below.file_name()) else {
        return Err(ErrorKind::NotFound.into());
    };
    let (parent, name) = (make_without_links(root, parent)?, CString::new(name.as_bytes())?);
    if unsafe { libc::mkdirat(parent.as_raw_fd(), name.as_ptr(), 0o777) } != 0 {
        let error = io::Error::last_os_error();
        if error.kind() != ErrorKind::AlreadyExists {
            return Err(error);
        }
    }
    open_without_links(root, below)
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
    /// How often records came or went when this was made.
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
        let mut had = Self { changes: store.changes(), ..Self::default() };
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
                all.push(One { unit: unit.to_owned(), path: path.clone(), content: content.clone(), began });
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
        // Of some results nobody knows any more where their link led.
        let any = self.links.get(&world::any_of(&link.content)).into_iter().flatten();
        let links = self.links.get(&link.content).into_iter().flatten().chain(any);
        let links = links.filter(move |one| is(&one.path, &link.at));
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
    world::is_any(content) || link.at.strip_prefix(at).is_ok_and(|below| has_in(store, content, below, &link.content))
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

/// Whether a result had a file or a link with this content at this path, or in a directory above it that it had as a whole. The store has
/// it then. `is` says whether an output is at a path. This looks at the outputs of all results.
pub fn had_there(store: &Store, at: &Path, content: &str, is: impl Fn(&Below, &Path) -> bool) -> bool {
    let mut had = false;
    let is_it = |kept: &Kept| match kept {
        Kept::Path(path, dir) if world::kind_of(dir).0 == Kind::Tree => {
            let name = Path::new(&path.path).file_name();
            let mut above = at.ancestors().skip(1).filter(|above| above.file_name() == name && is(path, above));
            above.any(|above| at.strip_prefix(above).is_ok_and(|below| has_in(store, dir, below, content)))
        }
        Kept::Path(path, one) => bare(one) == content && is(path, at),
        Kept::Text(_) => false,
    };
    store.each_result(|_, outputs, _| had = had || outputs.values().any(is_it));
    had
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

    /// The link leads to a directory of the same project, so that alone is no reason to refuse it.
    #[test]
    fn nothing_is_made_through_a_link_on_the_way() {
        let at = std::env::temp_dir().join(format!("engine-links-{}", std::process::id()));
        fs::create_dir_all(at.join("one/two")).unwrap();
        std::os::unix::fs::symlink("one", at.join("link")).unwrap();
        let top = File::open(&at).unwrap();
        let is_opened = |below: &str| {
            let opened = open_without_links(&top, Path::new(below));
            let other = open_one_by_one(&top, Path::new(below));
            let file = |one: &io::Result<File>| one.as_ref().ok().map(|one| one.metadata().unwrap().ino());
            assert_eq!(file(&opened), file(&other), "{below}: {opened:?} and {other:?}");
            opened.is_ok()
        };
        let is_made = |below: &str| make_without_links(&top, Path::new(below)).is_ok();
        let said = [is_opened("one/two"), is_made("one/new/more"), is_opened("link/two"), is_made("link/other")];
        let more = [is_opened(""), is_opened("./one"), is_opened("link"), is_opened("one/../.."), is_opened("none")];
        let (is_there, is_through) = (at.join("one/new/more").is_dir(), at.join("one/other").exists());
        fs::remove_dir_all(&at).unwrap();
        assert_eq!(said, [true, true, false, false]);
        assert_eq!(more, [true, true, false, false, false]);
        assert!(is_there && !is_through);
    }
}
