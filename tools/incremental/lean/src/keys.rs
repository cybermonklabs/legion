//! What a compile asked of its imports: its key record (`.qkeys`, `Lean.ModuleUsage.Keys`), which holds each question once as the
//! hash of its name, and no answer.

use crate::dec::{Dec, Hashes, Name};
use incremental::{Error, Result};
use sha2::{Digest as _, Sha256};

/// The version of the format that this reads.
pub const VERSION: u64 = 1;

/// Which questions the keys of a section stand for.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct Shape<'a> {
    /// The kind of the question, by Lean's number.
    pub kind: u8,
    /// What of it was asked.
    pub field: u8,
    /// The way in which the compile read it, which chooses the view. See [`through`].
    pub through: u8,
    /// A text that is added to each name of the section, or none.
    pub last: &'a str,
}

/// The ways in which a compile reads something.
#[allow(missing_docs)]
pub mod through {
    pub const LIST: u8 = 0;
    pub const PUBLIC: u8 = 1;
    pub const IR: u8 = 5;
}

/// What a record can say that went wrong in the recording.
#[allow(missing_docs)]
pub mod wrong {
    pub const HEARTBEATS: u8 = 1;
    pub const RECORDER_HEAP: u8 = 2;
    pub const LOADED_BEFORE: u8 = 3;
    pub const SERVER_IMPORTS: u8 = 4;
    pub const SEALED: u8 = 5;
    pub const TREE: u8 = 6;
    pub const IO: u8 = 7;
    pub const RUNTIME: u8 = 8;
}

/// Questions that share their shapes and their first name.
pub struct Section<'a> {
    /// What each key stands for.
    pub shapes: Vec<Shape<'a>>,
    /// The first name of the questions, where they have two.
    pub first: Name<'a>,
    /// The hashes of the names.
    pub keys: Hashes<'a>,
}

/// A key record.
pub struct Keys<'a> {
    /// The module.
    pub module: Name<'a>,
    /// The digest of the program that compiled, with its libraries, where that is known.
    pub runtime: Option<&'a [u8]>,
    /// Whether the compile loaded no import by a search in directories.
    pub is_search_free: bool,
    /// What the record says went wrong in the recording, with a text for each.
    pub flags: Vec<(u8, &'a str)>,
    /// The namespaces that were asked for and that an import gives as public.
    pub public: Hashes<'a>,
    /// Those that an import gives as private.
    pub private: Hashes<'a>,
    /// The questions.
    pub sections: Vec<Section<'a>>,
}

/// Reads a key record.
pub fn read(bytes: &[u8]) -> Result<Keys<'_>> {
    let mut from = Dec::open(bytes, b"QKEY", VERSION)?;
    let digest = from.take(32)?;
    let (module, _identity) = (from.name()?, from.bytes()?);
    let runtime = if from.byte()? == 1 { Some(from.bytes()?) } else { None };
    let is_search_free = from.byte()? == 1;
    let mut flags = Vec::new();
    for _ in 0..from.count()? {
        flags.push((from.byte()?, from.text()?));
    }
    if Sha256::digest(from.rest()).as_slice() != digest {
        return Err(Error::new("its keys do not have the digest that it says"));
    }
    let (public, private) = (from.hashes()?, from.hashes()?);
    let mut sections = Vec::new();
    for _ in 0..from.count()? {
        let mut shapes = Vec::new();
        for _ in 0..from.count()? {
            shapes.push(Shape { kind: from.byte()?, field: from.byte()?, through: from.byte()?, last: from.text()? });
        }
        sections.push(Section { shapes, first: from.name()?, keys: from.hashes()? });
    }
    from.end()?;
    Ok(Keys { module, runtime, is_search_free, flags, public, private, sections })
}
