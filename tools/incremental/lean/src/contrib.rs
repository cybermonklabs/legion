//! What a module gives to those that import it: its contribution record (`.qcontrib`, `Lean.ModuleUsage.Contrib`), which
//! holds a digest for each question that an importer can ask of it.

use crate::dec::{ANONYMOUS, Dec, Digest, Hashes, Name, hash, hex, with_last};
use incremental::Result;

/// The version of the format that this reads.
pub const VERSION: u64 = 9;

/// The digest that says that there is no such thing.
pub const ABSENT: Digest = [0; 2];

/// The digest of an item whose content nothing vouches for.
pub const UNVOUCHED: Digest = [u64::MAX; 2];

/// What a module's file shows to an importer, by the number of the view.
pub mod view {
    /// All of a file without the `module` header.
    pub const PLAIN: u8 = 0;
    /// What a file with the header exports.
    pub const EXPORTED: u8 = 1;
    /// All of a file with the header.
    pub const PRIVATE: u8 = 2;
    /// What the interpreter reads of it.
    pub const IR: u8 = 3;
}

/// The bits of [`Head::flags`].
pub mod flag {
    /// The file has the `module` header.
    pub const MODULE: u8 = 1;
    /// Its compile read something of its imports that no record says.
    pub const SEALED_READ: u8 = 4;
    /// Who opens the module with `import all` can read so.
    pub const SEALED: u8 = 8;
    /// The recording of its compile was complete.
    pub const COMPLETE: u8 = 16;
    /// The record was made from the files of a module, and not by its compile.
    pub const RECONSTRUCTED: u8 = 32;
}

/// An import line of a module.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Import<'a> {
    /// The module.
    pub module: Name<'a>,
    /// 1 for `all`, 2 for `public`, 4 for `meta`.
    pub flags: u8,
}

/// The start of a record.
pub struct Head<'a> {
    /// The module.
    pub module: Name<'a>,
    /// See [`flag`].
    pub flags: u8,
    /// With [`flag::SEALED_READ`], what its compile used that reads past the records.
    pub readers: Vec<Name<'a>>,
    /// Its imports, in the order in which they are written.
    pub imports: Vec<Import<'a>>,
    /// The SHA-256 of each part of its files that an importer loads, by part, in the order of the part's name: `lean` reads each
    /// part back right after it wrote it, and before it writes this record (`ContribHeader.outputs`). These are the `.olean`, and of
    /// a file with the `module` header also `olean.server` and `olean.private`, and `ir.sig` and `ir` where it writes them. Not the
    /// `.ilean`, the C code, or any record.
    pub outputs: Vec<(&'a str, &'a [u8])>,
    /// The views that it has, each with the digest of all that is in it.
    pub views: Vec<(u8, Digest)>,
    /// The names that it declares for the kernel.
    pub declared: Hashes<'a>,
    /// For each of them what the import compares with another declaration of the name.
    pub merges: Merges<'a>,
    /// The extensions of which it does not say what a search in their array gives.
    pub unsearched: Hashes<'a>,
}

/// What the import compares of each declared name (`Lean.ModuleUsage.HeadMerges`).
#[derive(Clone, Copy)]
pub struct Merges<'a> {
    kinds: &'a [u8],
    statements: &'a [u8],
}

/// The size of a statement in [`Merges`].
const STATEMENT: usize = 19;

/// The kinds of declarations that the import tells apart where two have one name ([`Merge::kind`]).
pub mod merge {
    /// A theorem.
    pub const THEOREM: u8 = 1;
    /// An axiom.
    pub const AXIOM: u8 = 2;
    /// An axiom with `unsafe`.
    pub const UNSAFE_AXIOM: u8 = 3;
    /// All else, which stands beside no other declaration.
    pub const OTHER: u8 = 4;
}

/// What the import compares of a declaration with another one of the name (`Lean.ModuleUsage.Merge`).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Merge {
    /// See [`merge`].
    pub kind: u8,
    /// The digest of what a theorem or an axiom states: its universe parameters, its type, and the names of the theorems that
    /// were proved together with it.
    pub statement: Digest,
    /// The hash of `p`, and `n`, where an axiom states `∀ …, p a₁ … aₙ`.
    pub head: Option<(u64, u64)>,
    /// `n` where the type is `∀ x₁ … xₙ, Prop`.
    pub arity: Option<u64>,
}

impl Head<'_> {
    /// Whether the file has the `module` header.
    pub fn is_module(&self) -> bool {
        self.flags & flag::MODULE != 0
    }

    /// Whether its compile read something of its imports that no record says. Two functions only read a clock, and that is
    /// no matter but for an importer with the option `usage.strict` (`Lake.Usage.clockOnly`).
    pub fn reads_past(&self, is_strict: bool) -> Result<bool> {
        let readers = self.readers.iter().map(|name| hash(name)).collect::<Result<Vec<u64>>>()?;
        let clock = |last| with_last(with_last(with_last(ANONYMOUS, "toolchainOnly"), "IO"), last);
        let clocks = [clock("monoNanosNowUnobserved"), clock("getNumHeartbeatsUnobserved")];
        let is_clock = !readers.is_empty() && readers.iter().all(|reader| clocks.contains(reader));
        Ok(self.flags & flag::SEALED_READ != 0 && (is_strict || !is_clock))
    }

    /// The digest of all that a view has.
    pub fn view(&self, view: u8) -> Option<Digest> {
        self.views.iter().find(|(one, _)| *one == view).map(|(_, digest)| *digest)
    }

    /// For each name that it declares, the statement of a theorem. `None` is for anything else, beside which another declaration
    /// of the name can not always stand, and where the start of the record does not say.
    pub fn statements(&self) -> impl Iterator<Item = (u64, Option<Digest>)> {
        let mut statements = self.merges.statements.as_chunks::<STATEMENT>().0.iter();
        self.declared.iter().zip(self.merges.kinds).map(move |(name, kind)| {
            let statement = if kind & 3 != 0 { statements.next() } else { None };
            let word = |at: usize, one: &[u8]| u64::from_le_bytes(one[at..at + 8].try_into().expect("they are eight"));
            (name, statement.filter(|_| kind & 0x83 == merge::THEOREM).map(|one| [word(0, one), word(8, one)]))
        })
    }
}

/// What an item answers.
#[derive(Clone, Copy, PartialEq, Eq, Hash, Debug)]
pub struct Key<'a> {
    /// The kind of the question, by the number that Lean gives it. See [`kind`].
    pub kind: u8,
    /// What of it is asked, by Lean's number.
    pub field: u8,
    /// The extension, or the module of a declaration. Empty where the kind has no such thing.
    pub first: Name<'a>,
    /// The name. Empty where the kind has none.
    pub name: Name<'a>,
    /// Further numbers of the key.
    pub words: &'a [u8],
}

/// The kinds of questions.
#[allow(missing_docs)]
pub mod kind {
    pub const CONST: u8 = 1;
    pub const RESOLVE: u8 = 2;
    pub const NAMESPACE: u8 = 3;
    pub const ENTRY: u8 = 4;
    pub const SCOPE: u8 = 5;
    pub const MODULE_ENTRIES: u8 = 6;
    pub const HEADER: u8 = 7;
    pub const INDEX: u8 = 8;
    pub const INSTANCES: u8 = 9;
    pub const CODE: u8 = 10;
    pub const SPEC: u8 = 11;
    pub const WHOLE: u8 = 12;
    pub const ALL_CONSTS: u8 = 13;
    pub const ALL_RESOLVED: u8 = 14;
    pub const TABLES: u8 = 15;
    pub const INITS: u8 = 16;
    pub const EXTRA: u8 = 17;
    pub const MODULE: u8 = 19;
    pub const MODULES: u8 = 20;
    pub const MODULE_PLACE: u8 = 21;
    pub const MODULE_ORDER: u8 = 22;
    pub const TOOLCHAIN: u8 = 23;
    pub const MODULES_UNDER: u8 = 24;
    pub const CONFLICTS: u8 = 33;
}

/// The fields of questions.
#[allow(missing_docs)]
pub mod field {
    pub const NONE: u8 = 0;
    pub const ANY: u8 = 5;
    pub const LIST: u8 = 6;
    pub const IMPORT_ALL: u8 = 7;
    pub const DECLARATION: u8 = 8;
    pub const PROVIDERS: u8 = 9;
    pub const IS_MODULE: u8 = 11;
    pub const FIND: u8 = 12;
    pub const CONTAINS: u8 = 13;
}

/// An answer that a module gives.
#[derive(Clone, Copy, Debug)]
pub struct Item<'a> {
    /// The view in which it stands.
    pub view: u8,
    /// What it answers.
    pub key: Key<'a>,
    /// The answer.
    pub digest: Digest,
}

/// A row of a declaration that code runs for when the module is loaded.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct Init<'a> {
    /// The view in which it stands.
    pub view: u8,
    /// The declaration, what makes it, and their digests with whether it is `meta`.
    pub row: (Name<'a>, Name<'a>, Digest, Digest, u8),
}

/// A whole record.
pub struct Contrib<'a> {
    /// Its start.
    pub head: Head<'a>,
    /// All that it answers, as `Contrib.items` gives it for a module that is not exported. The answers about all constants of a
    /// view are not here: they change with any of its constants.
    pub items: Vec<Item<'a>>,
    /// The rows of initializers, in order.
    pub inits: Vec<Init<'a>>,
    /// The extensions of which a view does not say what a search gives, and all names that a view gives.
    pub unsearched: Vec<(u8, Name<'a>)>,
    /// All names that a view gives.
    pub given: Vec<(u8, Name<'a>)>,
    /// Those of them that it declares for the kernel, each with what the import compares of it.
    pub declared: Vec<(u8, Name<'a>, Merge)>,
}

/// Reads the start of a record, which may be cut after it.
fn read_head<'a>(from: &mut Dec<'a>) -> Result<Head<'a>> {
    let (module, flags) = (from.name()?, from.byte()?);
    // The modules that it loaded by a search.
    for _ in 0..from.count()? {
        from.name()?;
    }
    let mut readers = Vec::new();
    for _ in 0..from.count()? {
        readers.push(from.name()?);
    }
    let mut imports = Vec::new();
    for _ in 0..from.count()? {
        imports.push(Import { module: from.name()?, flags: from.byte()? });
    }
    let mut outputs = Vec::new();
    for _ in 0..from.count()? {
        outputs.push((from.text()?, from.bytes()?));
    }
    let mut views = Vec::new();
    for _ in 0..from.count()? {
        views.push((from.byte()?, from.digest()?));
    }
    let declared = from.hashes()?;
    let merges = Merges { kinds: from.bytes()?, statements: from.bytes()? };
    // The numbers of arguments and the constants with which statements start.
    from.bytes()?;
    from.bytes()?;
    let _initialized = from.hashes()?;
    let stated = merges.kinds.iter().filter(|kind| **kind & 3 != 0).count();
    if merges.kinds.len() != declared.iter().count() || merges.statements.len() != stated * STATEMENT {
        return Err(incremental::Error::new("its start does not say one thing of each name that it declares"));
    }
    let unsearched = from.hashes()?;
    Ok(Head { module, flags, readers, imports, outputs, views, declared, merges, unsearched })
}

/// The start of a record.
pub fn head(bytes: &[u8]) -> Result<Head<'_>> {
    read_head(&mut Dec::open(bytes, b"QCTB", VERSION)?)
}

/// Reads a record.
pub fn read(bytes: &[u8]) -> Result<Contrib<'_>> {
    const NO: Name = b"";
    let mut from = Dec::open(bytes, b"QCTB", VERSION)?;
    let head = read_head(&mut from)?;
    let mut names = Vec::new();
    for _ in 0..from.count()? {
        names.push(from.name()?);
    }
    let one_of = |from: &mut Dec| {
        let place = from.count()?;
        names.get(place).copied().ok_or_else(|| incremental::Error::new("it names something that it does not have"))
    };
    let module = head.module;
    let is_compiled = head.flags & flag::RECONSTRUCTED == 0;
    let (mut items, mut inits, mut unsearched) = (Vec::new(), Vec::new(), Vec::new());
    let (mut given, mut declared) = (Vec::new(), Vec::new());
    let key = |kind, field, first, name| Key { kind, field, first, name, words: &[] };
    let mut push = |view, key, digest| items.push(Item { view, key, digest });
    // The constants, with what the import compares of each.
    for _ in 0..from.count()? {
        let (view, name, kinds) = (from.byte()?, one_of(&mut from)?, from.byte()?);
        let digests = [from.digest()?, from.digest()?, from.digest()?, from.digest()?];
        let mut merge = Merge { kind: from.byte()?, statement: ABSENT, head: None, arity: None };
        if merge.kind == 0 {
            merge.kind = merge::OTHER;
        } else {
            if merge.kind != merge::OTHER {
                merge.statement = from.digest()?;
            }
            if [merge::AXIOM, merge::UNSAFE_AXIOM].contains(&merge.kind) && from.flag()? {
                merge.head = Some((hash(one_of(&mut from)?)?, from.number()?));
            }
            if merge.kind != merge::THEOREM {
                merge.arity = from.number()?.checked_sub(1);
            }
        }
        for (field, digest) in (1..).zip(digests).filter(|(_, digest)| *digest != ABSENT) {
            push(view, key(kind::CONST, field, NO, name), digest);
        }
        push(view, key(kind::RESOLVE, field::NONE, NO, name), [0, kinds.into()]);
        if is_compiled && digests[0] != ABSENT {
            push(view, key(kind::EXTRA, field::DECLARATION, module, name), digests[0]);
        }
        given.push((view, name));
        if kinds & 1 != 0 {
            declared.push((view, name, merge));
        }
    }
    // A module that is not exported gives each namespace as private.
    for _ in 0..from.count()? {
        let (view, name, _) = (from.byte()?, one_of(&mut from)?, from.byte()?);
        push(view, key(kind::NAMESPACE, field::NONE, NO, name), [1, 1]);
    }
    for _ in 0..from.count()? {
        let (view, first, name, digest) = (from.byte()?, one_of(&mut from)?, one_of(&mut from)?, from.digest()?);
        push(view, key(kind::ENTRY, field::NONE, first, name), digest);
        let found = match from.byte()? {
            0 => continue,
            1 => digest,
            2 => from.digest()?,
            tag => {
                return Err(incremental::Error::new(format!("an entry has the tag {tag}")));
            }
        };
        push(view, key(kind::ENTRY, field::FIND, first, name), found);
        push(view, key(kind::ENTRY, field::CONTAINS, first, name), [1, 1]);
    }
    for _ in 0..from.count()? {
        let (view, extension, is_answered) = (from.byte()?, one_of(&mut from)?, from.flag()?);
        if !is_answered {
            unsearched.push((view, extension));
        }
    }
    for _ in 0..from.count()? {
        let (view, first, name) = (from.byte()?, one_of(&mut from)?, one_of(&mut from)?);
        push(view, key(kind::SCOPE, field::NONE, first, name), from.digest()?);
    }
    for _ in 0..from.count()? {
        let (view, first) = (from.byte()?, one_of(&mut from)?);
        push(view, key(kind::MODULE_ENTRIES, field::NONE, first, module), from.digest()?);
    }
    // The rows of an index. No compile asks one of them alone, and one that did is never kept (`rule::used`).
    for _ in 0..from.count()? {
        from.byte()?;
        one_of(&mut from)?;
        let count = from.count()?;
        from.take(count.saturating_mul(8))?;
        from.digest()?;
    }
    for of in [kind::INSTANCES, kind::CODE] {
        for _ in 0..from.count()? {
            let (view, name) = (from.byte()?, one_of(&mut from)?);
            push(view, key(of, field::NONE, NO, name), from.digest()?);
        }
    }
    for _ in 0..from.count()? {
        let (view, count) = (from.byte()?, from.count()?);
        let words = from.take(count.saturating_mul(8))?;
        push(view, Key { kind: kind::SPEC, field: field::NONE, first: NO, name: NO, words }, from.digest()?);
    }
    for _ in 0..from.count()? {
        let (view, name) = (from.byte()?, one_of(&mut from)?);
        push(view, key(kind::WHOLE, field::NONE, NO, name), from.digest()?);
    }
    for _ in 0..from.count()? {
        push(from.byte()?, key(kind::TABLES, field::NONE, NO, NO), from.digest()?);
    }
    for _ in 0..from.count()? {
        let view = from.byte()?;
        let row = (one_of(&mut from)?, one_of(&mut from)?, from.digest()?, from.digest()?, from.byte()?);
        inits.push(Init { view, row });
    }
    for _ in 0..from.count()? {
        push(from.byte()?, key(kind::HEADER, field::NONE, NO, module), from.digest()?);
    }
    if from.count()? != 0 {
        return Err(incremental::Error::new("it has rows for each command, which no compile writes"));
    }
    from.end()?;
    if is_compiled {
        for (view, digest) in &head.views {
            push(*view, key(kind::EXTRA, field::NONE, NO, module), *digest);
        }
    }
    Ok(Contrib { head, items, inits, unsearched, given, declared })
}

/// The first part of a compile's files whose SHA-256 `now` is not the one that its contribution record has, with the record's and
/// `now`'s, in hex. `lean` reads each part that an importer loads back right after it wrote it, and puts that into the record
/// ([`Head::outputs`]). `now` gives what a part has, where that is known. A record that can not be read, and a part
/// that the record or `now` does not have, hold nothing against the other.
pub fn not_as_recorded(record: &[u8], now: impl Fn(&str) -> Option<String>) -> Option<(String, String, String)> {
    let head = head(record).ok()?;
    head.outputs.iter().find_map(|(part, sha256)| {
        let (recorded, now) = (hex(sha256), now(part)?);
        (recorded != now).then(|| ((*part).to_owned(), recorded, now))
    })
}
