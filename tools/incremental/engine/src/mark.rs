//! The mark of a store: a file in it that says that this directory is one. The engine replaces and removes what is in its
//! store, and who starts it can name another directory by mistake, such as the project. So each way into a store comes through
//! here before it writes, renames or removes anything there.

use crate::{Error, On, Result};
use std::fs;
use std::io::{self, ErrorKind, Read as _, Write as _};
use std::os::unix::fs::{MetadataExt as _, OpenOptionsExt as _};
use std::path::Path;

/// The name of the mark.
pub const NAME: &str = "incremental-store";

/// How it begins.
const BEGINS: &str = "incremental store\n";

/// All that is in it. The rest is for a person who finds the directory.
const TEXT: &str = "incremental store
This directory is a store of incremental-engine. The engine removes from it what it does not need any more, so keep no file
of your own here.
";

/// How many names the error says.
const NAMED: usize = 3;

/// Makes this directory a store, where it is none yet: one that is not there, one that is empty, and a store from before there
/// was a mark get the mark. Any other directory is an error, and stays as it is.
///
/// The mark comes before all else in a new store. So an engine that is killed here leaves an empty directory or the beginning of
/// a mark, and the next one goes on from that.
pub fn make(dir: &Path) -> Result<()> {
    if is_there(dir)? {
        return Ok(());
    }
    fs::create_dir_all(dir).on(dir.display())?;
    // Two engines at once write the same bytes to the same places, so neither takes anything from the other. Where it can't be
    // written, as in an older store that may only be read, each engine looks again at what is in the store. A link that somebody
    // lays there meanwhile is not followed, as it leads to a file of theirs.
    let mut options = fs::File::options();
    let file = options.write(true).create(true).truncate(false).custom_flags(libc::O_NOFOLLOW).open(dir.join(NAME));
    let _ = file.and_then(|mut file| file.write_all(TEXT.as_bytes()));
    Ok(())
}

/// Whether this directory has the mark. One without it can become a store ([`make`]), or this is an error. Nothing is written.
pub fn is_there(dir: &Path) -> Result<bool> {
    let mark = dir.join(NAME);
    let is_marked = || Ok::<_, Error>(is_file(&mark) && begins_with(&mark, BEGINS)?);
    if is_marked()? {
        return Ok(true);
    }
    let mut others = others(dir)?;
    if others.is_empty() {
        return Ok(false);
    }
    // Another engine can have made the store since the first look. It made the mark first. No test shows this: the other engine
    // has to come just between the two looks, and a test can't hold this one there.
    if is_marked()? {
        return Ok(true);
    }
    others.sort_unstable();
    let more = others.len().saturating_sub(NAMED);
    others.truncate(NAMED);
    let more = if more > 0 { format!(" and {more} more") } else { String::new() };
    Err(Error::new(format!(
        "{}: this directory is no store, and nothing in it was changed. It has {}{more}, which no engine wrote. Give the store \
         a new or an empty directory of its own",
        dir.display(),
        others.join(", ")
    )))
}

/// What is in this directory that no engine wrote, by its path from here. Nothing where the directory is not there, is empty or
/// is a store.
///
/// A store from before the mark can have no key, because who starts the engine can give one. So it is known by all that is in it:
/// what the engine takes out of a store has a name there that only an engine gives.
fn others(dir: &Path) -> Result<Vec<String>> {
    let top = entries(dir)?;
    // Each engine made `records` first. Without it only a link can be there, which somebody laid before the first run so that a
    // part of the store is on another disk.
    let has_records = top.iter().any(|entry| entry.file_name() == "records");
    let mut others = Vec::new();
    for entry in top {
        let (name, path) = (entry.file_name().to_string_lossy().into_owned(), entry.path());
        let is_link = entry.file_type().is_ok_and(|kind| kind.is_symlink());
        if !has_records && !is_link && name != NAME {
            others.push(name);
        } else if let Some(is_engines) = names_in(&name).filter(|_| path.is_dir()) {
            for entry in entries(&path)? {
                // Of these two alone the engine makes directories.
                let is_dir = entry.file_type().is_ok_and(|kind| kind.is_dir());
                let can_be = !is_dir || name == "originals" || name == "scratch";
                let below = entry.file_name().to_string_lossy().into_owned();
                if !can_be || !is_engines(&below) {
                    others.push(format!("{name}/{below}"));
                }
            }
        } else if !is_engines(&name, &path) {
            others.push(name);
        }
    }
    Ok(others)
}

/// How the engine names what it puts into this directory of a store, where it takes something out of it or reads the names.
fn names_in(part: &str) -> Option<fn(&str) -> bool> {
    match part {
        // The engine has no `sets` and `loads` any more.
        "records" | "objects" | "views" | "layers" | "originals" | "halves" | "sets" | "loads" => Some(is_digest),
        "withdrawals" | "runs" => Some(is_number),
        "scratch" => Some(|name| name.trim_start_matches(".incremental-map-").split('-').all(is_number)),
        _ => None,
    }
}

/// Whether this at the top of a store is the engine's, where it is none of the directories with names of its own ([`names_in`]).
fn is_engines(name: &str, path: &Path) -> bool {
    let size = fs::metadata(path).map_or(0, |there| there.len());
    // One that a crash of the machine left empty holds nothing of anybody.
    let has_format = |kind: &str| size == 0 || names_its_bytes(path, kind).unwrap_or(false);
    match name {
        // The engine writes the rest into it, so it may be no file of somebody by another name.
        NAME => {
            let has_one_name = fs::symlink_metadata(path).is_ok_and(|there| there.nlink() == 1);
            has_one_name && is_file(path) && fs::read(path).is_ok_and(|bytes| TEXT.as_bytes().starts_with(&bytes))
        }
        "key" => size == 32,
        "last-time" => size == 0 || size == 8,
        // The engine had its layers in a file once.
        "layers" | "stamps" | "sound" | "left" => has_format(name),
        // The engine takes nothing out of these. `leanplug` keeps the first one, and a check in another place the second.
        "cache" | "elsewhere" | "damaged" => true,
        _ => {
            let kind = name.split_once('-').filter(|(_, version)| is_digest(version)).map(|(kind, _)| kind);
            kind.is_some_and(|kind| matches!(kind, "keeps" | "refused" | "differs") && has_format(kind))
        }
    }
}

/// Whether this is a file itself, and no link to one: no engine makes its mark a link.
fn is_file(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|there| there.is_file())
}

fn is_digest(name: &str) -> bool {
    name.len() == 64 && name.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f'))
}

fn is_number(name: &str) -> bool {
    !name.is_empty() && name.bytes().all(|byte| byte.is_ascii_digit())
}

/// What is in a directory. Nothing where it is not there.
fn entries(dir: &Path) -> Result<Vec<fs::DirEntry>> {
    match fs::read_dir(dir).and_then(Iterator::collect::<io::Result<Vec<_>>>) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(Vec::new()),
        entries => entries.on(dir.display()),
    }
}

/// Whether a file begins as each of the engine's does: with what it is, the version of that, and the digest of bytes in it. A
/// person can have written about "incremental layers 1" too, and not with a digest.
fn names_its_bytes(path: &Path, kind: &str) -> io::Result<bool> {
    let mut begins = Vec::new();
    fs::File::open(path)?.take(128).read_to_end(&mut begins)?;
    let begins = String::from_utf8_lossy(&begins);
    let rest = begins.strip_prefix(&format!("incremental {kind} ")).and_then(|rest| rest.split_once(' '));
    Ok(rest.is_some_and(|(version, rest)| is_number(version) && rest.get(..64).is_some_and(is_digest)))
}

/// Whether a file begins with this. One that is not there does not.
fn begins_with(path: &Path, text: &str) -> Result<bool> {
    let mut begins = Vec::new();
    match fs::File::open(path).and_then(|file| file.take(text.len() as u64).read_to_end(&mut begins)) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(false),
        read => read.map(|_| begins == text.as_bytes()).on(path.display()),
    }
}
