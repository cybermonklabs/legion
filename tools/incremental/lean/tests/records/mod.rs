//! Writes the two short records as Lean does (`Contrib.encode`, `Keys.encode`), from what a module gives by names and from
//! the questions that a compile asked.
//!
//! What they hold was held against the records of compiles of small projects by `lean` of Lean r27.2:
//!
//! - The start of a contribution record: the version (9), the module, the flags (80, and 81 with the `module` header), the
//!   imports with their flags, the views, and of each name that it declares the hash and what the import compares of it: 0 for
//!   `def`, 136 for `public def` in a file with the header, which exports it as an axiom of its type ([`Constant::exported`]).
//! - A key record: the version (1), the identity that the compile is given, that it searched no module (1), and no flags.
//!
//! They differ where no test rests on it. A contribution record lists one output, the olean, where a file with the header has
//! five: `ir`, `ir.sig`, `olean`, `olean.private` and `olean.server`. A key record names the module `User` and a runtime of
//! its own, where Lean names the module of the compile and the digest of its runtime. The rows after the start were not held
//! against Lean's byte for byte.
#![allow(dead_code, missing_docs)]

pub mod world;

use leanplug::contrib::{ABSENT, flag, kind, view};
use leanplug::dec::{self, Digest, mix};
use sha2::{Digest as _, Sha256};
use std::collections::{BTreeMap, BTreeSet};

/// The bit of a record's flags that says that the compile searched no module by its name (`searchFree`). Lean sets it where it
/// sets that of a complete record. The plug-in does not read it.
pub const SEARCH_FREE: u8 = 64;

/// Lean's `Enc`.
#[derive(Clone, Default)]
pub struct Enc(pub Vec<u8>);

impl Enc {
    pub fn byte(&mut self, byte: u8) -> &mut Self {
        self.0.push(byte);
        self
    }

    pub fn word(&mut self, word: u64) -> &mut Self {
        self.0.extend(word.to_le_bytes());
        self
    }

    pub fn number(&mut self, mut number: u64) -> &mut Self {
        while number >= 0x80 {
            self.0.push(number as u8 | 0x80);
            number >>= 7;
        }
        self.byte(number as u8)
    }

    pub fn text(&mut self, text: &str) -> &mut Self {
        self.word(text.len() as u64).0.extend(text.as_bytes());
        self
    }

    pub fn bytes(&mut self, bytes: &[u8]) -> &mut Self {
        self.number(bytes.len() as u64).0.extend(bytes);
        self
    }

    pub fn digest(&mut self, digest: Digest) -> &mut Self {
        self.word(digest[0]).word(digest[1])
    }

    /// A name with dots between its parts. A part of digits alone is a number, and the empty text is the anonymous name.
    pub fn name(&mut self, name: &str) -> &mut Self {
        let parts: Vec<&str> = name.split('.').filter(|part| !part.is_empty()).collect();
        self.text(&parts.len().to_string());
        for part in parts {
            let is_number = part.bytes().all(|byte| byte.is_ascii_digit());
            self.byte(if is_number { 2 } else { 1 }).text(part);
        }
        self
    }

    pub fn hashes(&mut self, hashes: &BTreeSet<u64>) -> &mut Self {
        let bytes: Vec<u8> = hashes.iter().flat_map(|hash| hash.to_le_bytes()).collect();
        self.bytes(&bytes)
    }
}

/// `Name.hash`.
pub fn hash(name: &str) -> u64 {
    dec::hash(&Enc::default().name(name).0).unwrap()
}

/// The digest of the content with this number.
pub fn digest(of: u64) -> Digest {
    [mix(of, 1), mix(of, 2)]
}

/// A constant of a module.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Constant {
    /// 1 for one of the kernel, 2 for compiled code.
    pub kinds: u8,
    /// Its digests as `semantic`, `exact`, `value` and `sig`.
    pub digests: [Digest; 4],
    /// What the import compares of it (`Lean.ModuleUsage.Merge`). Only one of the kernel has that.
    pub merge: Option<Merge>,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Merge {
    /// 1 for a theorem, 2 for an axiom, 3 for an unsafe one, 4 for anything else.
    pub kind: u8,
    pub key: Digest,
    pub head: Option<(String, u64)>,
    pub arity: Option<u64>,
}

impl Constant {
    /// A definition with this content.
    pub fn definition(of: u64) -> Self {
        let merge = Merge { kind: 4, key: ABSENT, head: None, arity: None };
        Self { kinds: 1, digests: [1, 2, 3, 4].map(|field| digest(mix(of, field))), merge: Some(merge) }
    }

    /// What a file with the `module` header exports of a definition of the type `Nat` that it declares `public`: an axiom of
    /// that type, without the value. What it states is the type alone, the same in each module.
    pub fn exported(of: u64) -> Self {
        let merge = Merge { kind: 2, key: digest(5), head: Some(("Nat".to_owned(), 0)), arity: None };
        Self { merge: Some(merge), ..Self::definition(of) }
    }

    /// A theorem that states `statement`, with the proof `of`.
    pub fn theorem(statement: u64, of: u64) -> Self {
        let merge = Merge { kind: 1, key: digest(statement), head: None, arity: None };
        Self { merge: Some(merge), ..Self::definition(of) }
    }

    /// A name that only the compiler has.
    pub fn compiled() -> Self {
        Self { kinds: 2, digests: [ABSENT; 4], merge: None }
    }
}

/// An initializer: what makes the declaration, their digests, and whether it is `meta`.
pub type Init = (String, Digest, Digest, bool);

/// Gives a map this under this key.
pub fn put<K: Ord, V>(to: &mut BTreeMap<K, V>, key: K, value: V) {
    to.insert(key, value);
}

/// What a view of a module gives, by names.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash)]
pub struct Rows {
    pub constants: BTreeMap<String, Constant>,
    pub namespaces: BTreeSet<String>,
    /// By the extension and the name: the digest of all entries, and of the one that a search finds where there are several.
    pub entries: BTreeMap<(String, String), (Digest, Option<Digest>)>,
    /// The extensions of whose arrays the record knows, each with whether it says what a search there gives.
    pub arrays: BTreeMap<String, bool>,
    pub scopes: BTreeMap<(String, String), Digest>,
    /// The digest of all entries of an extension.
    pub module_entries: BTreeMap<String, Digest>,
    pub index: BTreeMap<(String, Vec<u64>), Digest>,
    pub instances: BTreeMap<String, Digest>,
    pub code: BTreeMap<String, Digest>,
    pub specializations: BTreeMap<[u64; 2], Digest>,
    pub whole: BTreeMap<String, Digest>,
    pub tables: Option<Digest>,
    pub inits: BTreeMap<String, Init>,
    pub header: Option<Digest>,
}

enum Part {
    Name(String),
    Raw(Vec<u8>),
}

type Row = Vec<Part>;

/// How many kinds of rows a view has.
const SECTIONS: usize = 14;

fn name(name: &str) -> Part {
    Part::Name(name.to_owned())
}

fn raw(written: &mut Enc) -> Part {
    Part::Raw(std::mem::take(&mut written.0))
}

fn digest_part(digest: &Digest) -> Part {
    raw(Enc::default().digest(*digest))
}

fn words_part(words: &[u64]) -> Part {
    let mut to = Enc::default();
    to.number(words.len() as u64);
    for word in words {
        to.word(*word);
    }
    raw(&mut to)
}

/// Rows in the order of their keys: names by their hashes, as Lean orders them (`Name.quickLt`), and then words.
fn in_order(rows: impl Iterator<Item = (Vec<u64>, Row)>) -> Vec<Row> {
    let mut rows: Vec<(Vec<u64>, Row)> = rows.collect();
    rows.sort_by(|one, other| one.0.cmp(&other.0));
    rows.into_iter().map(|(_, row)| row).collect()
}

fn of_names(rows: &BTreeMap<String, Digest>) -> Vec<Row> {
    in_order(rows.iter().map(|(of, digest)| (vec![hash(of)], vec![name(of), digest_part(digest)])))
}

impl Constant {
    fn row(&self, of: &str) -> Row {
        let mut digests = Enc::default();
        digests.byte(self.kinds);
        for digest in self.digests {
            digests.digest(digest);
        }
        let mut row = vec![name(of), raw(&mut digests)];
        let Some(merge) = &self.merge else {
            row.push(Part::Raw(vec![0]));
            return row;
        };
        row.push(Part::Raw(vec![merge.kind]));
        if merge.kind != 4 {
            row.push(digest_part(&merge.key));
        }
        if merge.kind == 2 || merge.kind == 3 {
            row.push(Part::Raw(vec![u8::from(merge.head.is_some())]));
            if let Some((head, count)) = &merge.head {
                row.extend([name(head), raw(Enc::default().number(*count))]);
            }
        }
        if merge.kind != 1 {
            row.push(raw(Enc::default().number(merge.arity.map_or(0, |arity| arity + 1))));
        }
        row
    }
}

impl Rows {
    pub fn constant(&mut self, name: &str, of: u64) {
        self.constants.insert(name.to_owned(), Constant::definition(of));
    }

    pub fn compiled(&mut self, name: &str) {
        self.constants.insert(name.to_owned(), Constant::compiled());
    }

    pub fn namespace(&mut self, name: &str) {
        self.namespaces.insert(name.to_owned());
    }

    /// The entry of an extension for a name. Where the extension's array can be searched, a search finds this one.
    pub fn entry(&mut self, extension: &str, name: &str, of: u64) {
        self.entries.insert((extension.to_owned(), name.to_owned()), (digest(of), None));
    }

    /// Says whether the record knows what a search in the array of this extension gives.
    pub fn array(&mut self, extension: &str, is_answered: bool) {
        self.arrays.insert(extension.to_owned(), is_answered);
    }

    pub fn init(&mut self, name: &str, of: u64) {
        self.inits.insert(name.to_owned(), (format!("{name}.make"), digest(of), digest(mix(of, 1)), false));
    }

    /// The arrays that the record lists. Lean lists none without an entry.
    pub fn listed(&self) -> impl Iterator<Item = (&String, &bool)> {
        self.arrays.iter().filter(|(extension, _)| self.entries.keys().any(|(of, _)| of == *extension))
    }

    fn sections(&self) -> [Vec<Row>; SECTIONS] {
        let pairs = |rows: &BTreeMap<(String, String), Digest>| {
            let row = |((first, second), digest): (&(String, String), &Digest)| {
                (vec![hash(first), hash(second)], vec![name(first), name(second), digest_part(digest)])
            };
            in_order(rows.iter().map(row))
        };
        let entry = |((extension, of), (digest, found)): (&(String, String), &(Digest, Option<Digest>))| {
            let is_answered = self.arrays.get(extension) == Some(&true);
            let selected = match found {
                _ if !is_answered => Part::Raw(vec![0]),
                None => Part::Raw(vec![1]),
                Some(found) => raw(Enc::default().byte(2).digest(*found)),
            };
            (vec![hash(extension), hash(of)], vec![name(extension), name(of), digest_part(digest), selected])
        };
        let array = |(extension, is_answered): (&String, &bool)| {
            (vec![hash(extension)], vec![name(extension), Part::Raw(vec![u8::from(*is_answered)])])
        };
        let index = |((extension, words), digest): (&(String, Vec<u64>), &Digest)| {
            let key = [hash(extension)].into_iter().chain(words.iter().copied()).collect();
            (key, vec![name(extension), words_part(words), digest_part(digest)])
        };
        let init = |(of, (by, one, other, is_meta)): (&String, &Init)| {
            let rest = raw(Enc::default().digest(*one).digest(*other).byte(u8::from(*is_meta)));
            (vec![hash(of)], vec![name(of), name(by), rest])
        };
        [
            in_order(self.constants.iter().map(|(of, constant)| (vec![hash(of)], constant.row(of)))),
            in_order(self.namespaces.iter().map(|of| (vec![hash(of)], vec![name(of), Part::Raw(vec![1])]))),
            in_order(self.entries.iter().map(entry)),
            in_order(self.listed().map(array)),
            pairs(&self.scopes),
            of_names(&self.module_entries),
            in_order(self.index.iter().map(index)),
            of_names(&self.instances),
            of_names(&self.code),
            in_order(
                self.specializations
                    .iter()
                    .map(|(words, digest)| (words.to_vec(), vec![words_part(words), digest_part(digest)])),
            ),
            of_names(&self.whole),
            self.tables.iter().map(|digest| vec![digest_part(digest)]).collect(),
            in_order(self.inits.iter().map(init)),
            self.header.iter().map(|digest| vec![digest_part(digest)]).collect(),
        ]
    }

    /// `Contrib.viewDigest`.
    pub fn digest(&self, view: u8) -> Digest {
        let mut to = Enc::default();
        to.byte(view);
        for section in self.sections() {
            to.number(section.len() as u64);
            for part in section.into_iter().flatten() {
                match part {
                    Part::Name(name) => {
                        to.name(&name);
                    }
                    Part::Raw(raw) if raw.windows(16).any(|part| part == [0xff; 16]) => return [u64::MAX; 2],
                    Part::Raw(raw) => to.0.extend(raw),
                }
            }
        }
        let digest = Sha256::digest(&to.0);
        [0, 8].map(|at| u64::from_be_bytes(digest[at..at + 8].try_into().unwrap()))
    }
}

/// A module as its contribution record has it.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Module {
    pub name: String,
    pub flags: u8,
    /// The names of what its compile used that reads past the records.
    pub readers: Vec<String>,
    /// Its import lines: 1 for `all`, 2 for `public`, 4 for `meta`.
    pub imports: Vec<(String, u8)>,
    /// The digest of the olean that the compile wrote. A real one is of its bytes, so another source gives another record.
    pub olean: [u8; 32],
    pub views: BTreeMap<u8, Rows>,
}

/// A file without the `module` header that gives this.
pub fn plain(name: &str, give: impl FnOnce(&mut Rows)) -> Module {
    let mut rows = Rows::default();
    give(&mut rows);
    let views = BTreeMap::from([(view::PLAIN, rows)]);
    Module {
        name: name.to_owned(),
        flags: flag::COMPLETE | SEARCH_FREE,
        readers: Vec::new(),
        imports: Vec::new(),
        olean: [7; 32],
        views,
    }
}

/// A file with the `module` header, by what it has in all and by what the interpreter reads of it. It exports nothing.
pub fn with_header(name: &str, give: impl FnOnce(&mut Rows), code: impl FnOnce(&mut Rows)) -> Module {
    let (mut rows, mut of_code) = (Rows::default(), Rows::default());
    give(&mut rows);
    code(&mut of_code);
    let views = BTreeMap::from([(view::EXPORTED, Rows::default()), (view::PRIVATE, rows), (view::IR, of_code)]);
    let flags = flag::COMPLETE | flag::MODULE | SEARCH_FREE;
    Module { name: name.to_owned(), flags, readers: Vec::new(), imports: Vec::new(), olean: [7; 32], views }
}

/// What the start of a record says of the names that it declares, and what the import compares of each.
struct Declared {
    names: BTreeSet<u64>,
    kinds: Vec<u8>,
    statements: Enc,
    arities: Vec<u8>,
    heads: BTreeSet<u64>,
}

impl Module {
    pub fn is_module(&self) -> bool {
        self.flags & flag::MODULE != 0
    }

    pub fn imports(mut self, imports: &[(&str, u8)]) -> Self {
        self.imports = imports.iter().map(|(name, flags)| ((*name).to_owned(), *flags)).collect();
        self
    }

    /// The digest that the record gives for the olean of this compile.
    pub fn olean(mut self, olean: [u8; 32]) -> Self {
        self.olean = olean;
        self
    }

    /// `Contrib.mergesOf`.
    fn declared(&self) -> Declared {
        type Views<'a> = (Option<&'a Merge>, Option<&'a Merge>, bool);
        let mut rows: BTreeMap<u64, Views> = BTreeMap::new();
        let mut heads = BTreeSet::new();
        for (view, (name, constant)) in
            self.views.iter().flat_map(|(view, rows)| rows.constants.iter().map(move |one| (*view, one)))
        {
            let Some(merge) = constant.merge.as_ref().filter(|_| constant.kinds & 1 != 0) else { continue };
            heads.extend(merge.head.iter().map(|(head, _)| hash(head)));
            let (own, exported, is_odd) = rows.entry(hash(name)).or_default();
            match view {
                view::EXPORTED => (*is_odd, *exported) = (*is_odd || exported.is_some(), Some(merge)),
                view::IR => *is_odd = true,
                _ => (*is_odd, *own) = (*is_odd || own.is_some(), Some(merge)),
            }
        }
        let other = Merge { kind: 4, key: ABSENT, head: None, arity: None };
        let (mut kinds, mut statements, mut arities) = (Vec::new(), Enc::default(), Vec::new());
        for (own_row, exported_row, is_odd) in rows.values() {
            let own = own_row.unwrap_or(&other);
            let exported = exported_row.unwrap_or(own);
            let tag = exported_row.map_or(0, |merge| merge.kind << 2);
            let arity_bit = match own.arity.or(exported.arity) {
                None => 0,
                Some(count) => {
                    let is_another = own_row.is_some() && own.kind != 1 && own.arity != exported.arity;
                    if *is_odd || count >= 256 || is_another { 64 } else { 32 }
                }
            };
            if arity_bit == 32 {
                arities.push(own.arity.or(exported.arity).unwrap_or(0) as u8);
            }
            let head = own.head.as_ref().or(exported.head.as_ref());
            let is_said = !is_odd
                && own_row.is_some()
                && (own.kind == 4) == (exported.kind == 4)
                && own.key == exported.key
                && (exported.kind == 1 || exported.head.as_ref() == head);
            if !is_said {
                kinds.push(128 | tag | arity_bit);
                continue;
            }
            let own_kind = if own.kind == 4 { 0 } else { own.kind };
            kinds.push(own_kind | tag | arity_bit);
            if own_kind != 0 {
                let place =
                    head.map(|(head, count)| (heads.iter().position(|one| *one == hash(head)).unwrap(), *count));
                let (place, count) = place.unwrap_or((0xffff, 0));
                let place = u16::try_from(place).unwrap().to_le_bytes();
                statements.digest(own.key).byte(place[0]).byte(place[1]).byte(count as u8);
            }
        }
        Declared { names: rows.keys().copied().collect(), kinds, statements, arities, heads }
    }

    /// The bytes of its record.
    pub fn encode(&self) -> Vec<u8> {
        let mut to = Enc(b"QCTB".to_vec());
        to.number(leanplug::contrib::VERSION).name(&self.name).byte(self.flags).number(0);
        let mut readers = self.readers.clone();
        readers.sort_by_key(|reader| hash(reader));
        to.number(readers.len() as u64);
        for reader in &readers {
            to.name(reader);
        }
        to.number(self.imports.len() as u64);
        for (module, flags) in &self.imports {
            to.name(module).byte(*flags);
        }
        to.number(1).text("olean").bytes(&self.olean);
        to.number(self.views.len() as u64);
        for (view, rows) in &self.views {
            to.byte(*view).digest(rows.digest(*view));
        }
        let declared = self.declared();
        to.hashes(&declared.names).bytes(&declared.kinds).bytes(&declared.statements.0).bytes(&declared.arities);
        to.hashes(&declared.heads);
        let rows = || self.views.values();
        to.hashes(&rows().flat_map(|rows| rows.inits.keys()).map(|name| hash(name)).collect());
        let unsearched = rows().flat_map(|rows| rows.listed().filter(|(_, is_answered)| !**is_answered));
        to.hashes(&unsearched.map(|(extension, _)| hash(extension)).collect());

        let views: Vec<(u8, [Vec<Row>; SECTIONS])> =
            self.views.iter().map(|(view, rows)| (*view, rows.sections())).collect();
        let parts = views.iter().flat_map(|(_, sections)| sections.iter().flatten().flatten());
        let names = parts.filter_map(|part| if let Part::Name(name) = part { Some(name) } else { None });
        let names: BTreeMap<u64, &String> = names.map(|name| (hash(name), name)).collect();
        to.number(names.len() as u64);
        for name in names.values() {
            to.name(name);
        }
        for section in 0..SECTIONS {
            to.number(views.iter().map(|(_, sections)| sections[section].len() as u64).sum());
            for (view, sections) in &views {
                for row in &sections[section] {
                    to.byte(*view);
                    for part in row {
                        match part {
                            Part::Name(name) => {
                                to.number(names.range(..hash(name)).count() as u64);
                            }
                            Part::Raw(raw) => to.0.extend(raw),
                        }
                    }
                }
            }
        }
        to.number(0);
        to.0
    }
}

/// A question of a compile. A kind uses of its names and words what Lean's `QKind.keyNames` says.
#[derive(Clone, Debug, Default, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Question {
    pub kind: u8,
    pub field: u8,
    pub through: u8,
    /// The extension, or the first of two modules, or the module of a declaration.
    pub first: String,
    pub name: String,
    pub words: Vec<u64>,
    /// A text that the record keeps beside the name and that belongs to the end of it.
    pub last: &'static str,
}

impl Question {
    pub fn new(kind: u8, field: u8, through: u8, name: &str) -> Self {
        Self { kind, field, through, name: name.to_owned(), ..Self::default() }
    }

    pub fn first(mut self, first: &str) -> Self {
        self.first = first.to_owned();
        self
    }

    /// The name that it asks of.
    pub fn whole(&self) -> String {
        if self.last.is_empty() { self.name.clone() } else { format!("{}.{}", self.name, self.last) }
    }

    /// `Question.sectionKey`.
    fn key(&self) -> u64 {
        match self.kind {
            kind::EXTRA if self.field == 8 => mix(mix(7, hash(&self.first)), hash(&self.name)),
            kind::MODULE_ORDER => mix(mix(7, hash(&self.first)), hash(&self.name)),
            kind::SPEC => self.words.iter().fold(0, |key, word| mix(key, *word)),
            kind::INDEX => self.words.iter().fold(hash(&self.name), |key, word| mix(key, *word)),
            kind::ALL_CONSTS | kind::ALL_RESOLVED | kind::TABLES | kind::INITS => 0,
            kind::MODULES | kind::TOOLCHAIN | kind::CONFLICTS => 0,
            _ => hash(&self.name),
        }
    }
}

/// What the key record of a compile says.
#[derive(Clone, Debug, Default)]
pub struct Asked {
    pub questions: BTreeSet<Question>,
    /// The namespaces among them that an import gives as public, and as private.
    pub public: BTreeSet<String>,
    pub private: BTreeSet<String>,
    pub flags: Vec<(u8, String)>,
}

impl Asked {
    /// The bytes of the record. Kinds of questions that are asked of the same names stand in one section.
    pub fn encode(&self) -> Vec<u8> {
        type Shape = (u8, u8, u8, &'static str);
        let mut keys: BTreeMap<(&str, Shape), BTreeSet<u64>> = BTreeMap::new();
        for one in &self.questions {
            let first = if (kind::ENTRY..=kind::MODULE_ENTRIES).contains(&one.kind) { &one.first } else { "" };
            keys.entry((first, (one.kind, one.field, one.through, one.last))).or_default().insert(one.key());
        }
        let mut sections: BTreeMap<(&str, BTreeSet<u64>), Vec<Shape>> = BTreeMap::new();
        for ((first, shape), keys) in keys {
            sections.entry((first, keys)).or_default().push(shape);
        }
        let hashes = |names: &BTreeSet<String>| names.iter().map(|name| hash(name)).collect();
        let mut rest = Enc::default();
        rest.hashes(&hashes(&self.public)).hashes(&hashes(&self.private)).number(sections.len() as u64);
        for ((first, keys), shapes) in &sections {
            rest.number(shapes.len() as u64);
            for (kind, field, through, last) in shapes {
                rest.byte(*kind).byte(*field).byte(*through).text(last);
            }
            rest.name(first).hashes(keys);
        }
        let mut to = Enc(b"QKEY".to_vec());
        to.number(leanplug::keys::VERSION).0.extend(Sha256::digest(&rest.0));
        to.name("User").bytes(&[1; 32]).byte(1).bytes(&[2; 32]).byte(1).number(self.flags.len() as u64);
        for (flag, text) in &self.flags {
            to.byte(*flag).text(text);
        }
        to.0.extend(rest.0);
        to.0
    }
}
