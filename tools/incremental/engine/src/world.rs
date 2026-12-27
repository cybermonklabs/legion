//! The questions that no language owns: files, directories, variables and programs.
//!
//! The content of a file is the digest of its bytes, and `… x` where it may be executed. The content of a directory is
//! `tree …`, with the digest of a list that has the name and the content of each entry.

use crate::message::{Answer, Question};
use sha2::{Digest, Sha256};
use std::cell::{Ref, RefCell};
use std::collections::HashMap;
use std::fmt::Write as _;
use std::fs::{self, File, FileType, Metadata};
use std::io::{self, ErrorKind, Read, Write as _};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::{FileTypeExt, MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime};

/// What stands before the target of a symbolic link in a list.
pub const LINK: &[u8] = b"link ";

/// How long ago a file must have changed before its times can show a later change. A file system gives the same time to
/// all that happens within one tick of the kernel, which is at most 10 ms.
const TICK: Duration = Duration::from_millis(50);

/// The directory in which the work is done, with the environment of this process.
pub struct World {
    root: PathBuf,
    seen: RefCell<Stamps>,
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

/// The content of files, each with the stamp that it had.
pub type Stamps = HashMap<PathBuf, (Stamp, String)>;

impl Stamp {
    fn of(there: &Metadata) -> Self {
        Self {
            file: (there.dev(), there.ino()),
            size: there.size(),
            mode: there.mode(),
            changed: (there.ctime(), there.ctime_nsec()),
            modified: (there.mtime(), there.mtime_nsec()),
        }
    }

    fn since(&self, moment: SystemTime) -> bool {
        let since = moment.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let since = (since.as_secs().cast_signed(), i64::from(since.subsec_nanos()));
        self.changed >= since || self.modified >= since
    }
}

impl World {
    /// Paths that are not absolute are below `root`.
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self { root: root.into(), seen: RefCell::default() }
    }

    /// Takes what an earlier engine saw.
    pub fn remember(&self, stamps: Stamps) {
        self.seen.borrow_mut().extend(stamps);
    }

    /// What this one saw, with what it took.
    pub fn seen(&self) -> Ref<'_, Stamps> {
        self.seen.borrow()
    }

    /// Where a path is.
    pub fn place(&self, path: &str) -> PathBuf {
        self.root.join(path)
    }

    /// Today's answer, or `None` where the question is not one of these.
    pub fn answer(&self, question: &Question) -> Option<Answer> {
        let found = match question {
            Question::File(path) => self.file(&self.place(path)),
            Question::Link(path) => link(&self.place(path)),
            Question::Dir(path) => dir(&self.place(path), &[]),
            Question::DirWithout(path, names) => dir(&self.place(path), names),
            Question::Tree(path) => content(&self.place(path), &mut |object| object.digest()),
            Question::Variable(name) => return Some(variable(name)),
            Question::Program(name) => self.program(name),
            Question::Output(..)
            | Question::Units(_)
            | Question::Asks(_)
            | Question::MayKeep(_)
            | Question::Own(..) => {
                return None;
            }
        };
        Some(match found {
            Ok(text) => Answer::Found(text),
            Err(error) if matches!(error.kind(), ErrorKind::NotFound | ErrorKind::NotADirectory) => Answer::Absent,
            Err(_) => Answer::Unknown,
        })
    }

    /// Whether what the question asks may have changed at or after this moment, as far as the times of files show it.
    pub fn changed_since(&self, question: &Question, moment: SystemTime) -> bool {
        match question {
            Question::File(path) | Question::Dir(path) => changed(&self.place(path), moment, false),
            Question::Link(path) => {
                fs::symlink_metadata(self.place(path)).is_ok_and(|there| Stamp::of(&there).since(moment))
            }
            Question::DirWithout(..) => false,
            Question::Tree(path) => changed(&self.place(path), moment, true),
            _ => false,
        }
    }

    /// Whether the times of what the question asks say nothing, because the kernel makes it up when it is read. Then only
    /// its content can be compared.
    pub fn has_no_times(&self, question: &Question) -> bool {
        match question {
            Question::File(path) | Question::Dir(path) | Question::DirWithout(path, _) | Question::Tree(path) => {
                is_made_up(&self.place(path))
            }
            _ => false,
        }
    }

    /// Whether this content is at this path.
    pub fn has(&self, path: &str, there: &str) -> bool {
        let question = match kind_of(there).0 {
            Kind::Tree => Question::Tree(path.to_owned()),
            Kind::File | Kind::Program => Question::File(path.to_owned()),
        };
        self.answer(&question) == Some(Answer::Found(there.to_owned()))
    }

    fn file(&self, path: &Path) -> io::Result<String> {
        let there = fs::metadata(path)?;
        if !there.is_file() {
            return Ok(kind(there.file_type()).to_owned());
        }
        let stamp = Stamp::of(&there);
        if let Some((_, content)) = self.seen.borrow().get(path).filter(|(seen, _)| *seen == stamp) {
            return Ok(content.clone());
        }
        let content = content(path, &mut |object| object.digest())?;
        if stamp == Stamp::of(&fs::metadata(path)?) && !stamp.since(SystemTime::now() - TICK) && !is_made_up(path) {
            self.seen.borrow_mut().insert(path.to_owned(), (stamp, content.clone()));
        }
        Ok(content)
    }

    fn program(&self, name: &str) -> io::Result<String> {
        let path = std::env::var_os("PATH").unwrap_or_default();
        for place in std::env::split_paths(&path).map(|dir| self.root.join(dir).join(name)) {
            if fs::metadata(&place).is_ok_and(|there| there.is_file() && runs(&there)) {
                return Ok(format!("{} {}", place.display(), self.file(&place)?));
            }
        }
        Err(ErrorKind::NotFound.into())
    }
}

/// The digest of these bytes, as the engine writes it.
pub fn digest(bytes: &[u8]) -> String {
    hex(Sha256::new_with_prefix(bytes))
}

fn hex(hash: Sha256) -> String {
    hash.finalize().iter().fold(String::with_capacity(64), |mut text, byte| {
        let _ = write!(text, "{byte:02x}");
        text
    })
}

/// The digest of a file, which is also copied to `to`.
pub fn copy(from: &Path, to: Option<&Path>) -> io::Result<String> {
    let mut from = File::open(from)?;
    let mut to = to.map(File::create).transpose()?;
    let mut hash = Sha256::new();
    let mut part = vec![0; 1 << 17];
    loop {
        let size = from.read(&mut part)?;
        if size == 0 {
            return Ok(hex(hash));
        }
        hash.update(&part[..size]);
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
}

/// What a content is of, and its digest.
pub fn kind_of(content: &str) -> (Kind, &str) {
    match (content.strip_prefix("tree "), content.strip_suffix(" x")) {
        (Some(digest), _) => (Kind::Tree, digest),
        (None, Some(digest)) => (Kind::Program, digest),
        (None, None) => (Kind::File, content),
    }
}

/// What a digest in a content is of.
pub enum Object<'a> {
    /// A file, by its path.
    File(&'a Path),
    /// The list of a directory.
    List(&'a [u8]),
}

impl Object<'_> {
    /// Its digest.
    pub fn digest(&self) -> io::Result<String> {
        match self {
            Self::File(path) => copy(path, None),
            Self::List(bytes) => Ok(digest(bytes)),
        }
    }
}

/// The content of the file or directory at a path. `digest` gives the digest of each part.
pub fn content(path: &Path, digest: &mut dyn FnMut(Object) -> io::Result<String>) -> io::Result<String> {
    let there = fs::metadata(path)?;
    if there.is_file() {
        return Ok(digest(Object::File(path))? + if runs(&there) { " x" } else { "" });
    }
    if !there.is_dir() {
        return Err(io::Error::other(format!("{} is no file and no directory", path.display())));
    }
    let mut list = Vec::new();
    for entry in names(path)? {
        let content = if entry.file_type()?.is_symlink() {
            [LINK, fs::read_link(entry.path())?.as_os_str().as_bytes()].concat()
        } else {
            content(&entry.path(), digest)?.into_bytes()
        };
        add(&mut list, &entry.file_name().into_vec());
        add(&mut list, &content);
    }
    Ok(format!("tree {}", digest(Object::List(&list))?))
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

fn variable(name: &str) -> Answer {
    match std::env::var_os(name) {
        None => Answer::Absent,
        Some(value) => value.into_string().map_or(Answer::Unknown, Answer::Found),
    }
}

fn runs(there: &Metadata) -> bool {
    there.permissions().mode() & 0o111 != 0
}

fn names(path: &Path) -> io::Result<Vec<fs::DirEntry>> {
    let mut entries = fs::read_dir(path)?.collect::<io::Result<Vec<_>>>()?;
    entries.sort_by_key(fs::DirEntry::file_name);
    Ok(entries)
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
    let to = fs::read_link(path)?.into_os_string().into_string();
    to.map(|to| format!("link {to}")).map_err(|_| io::Error::other("the link points to no text"))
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

/// Whether a path, with its links followed, is in one of the trees that the kernel makes up. It forgets such a file when
/// memory is short, and gives it a new time when somebody looks it up again.
fn is_made_up(path: &Path) -> bool {
    let path = path.canonicalize();
    path.is_ok_and(|path| ["/proc", "/sys"].iter().any(|tree| path.starts_with(tree)))
}

fn changed(path: &Path, moment: SystemTime, below: bool) -> bool {
    let Ok(there) = fs::metadata(path) else { return false };
    Stamp::of(&there).since(moment) && !is_made_up(path)
        || below && names(path).is_ok_and(|entries| entries.iter().any(|entry| changed(&entry.path(), moment, true)))
}
