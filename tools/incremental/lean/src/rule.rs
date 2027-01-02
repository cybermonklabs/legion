//! Which keys a compile used of what its imports give, and under which keys two contributions of a module give something
//! else. A module compiles again if one of the second is among the first.
//!
//! This is what Lake decides with the same two records (`Lake.Usage.Asked.readers`, `DeltaPlan.moves`), as keys that a
//! machine can compare which knows nothing of Lean. It holds for a file without the `module` header, which loads all of each
//! module below it. Where a question reads more than the item that it names, the rule stands on both sides: a compile that
//! asked for a constant also used "who declares this name", and a module whose declaration comes or goes gives that key.

use crate::contrib::{self, Contrib, Item, Key, UNVOUCHED, field, flag, kind, view};
use crate::dec::{ANONYMOUS, Digest, Name, Split, hash, mix, prefixes, prefixes_of_text, split, with_last};
use crate::keys::{Keys, Shape, through};
use incremental::message::{Group, Used};
use incremental::{Error, Result};
use std::collections::{BTreeMap, HashMap};

/// Kinds of keys that Lean has no number for.
mod more {
    /// Whether an import declares the name.
    pub const DECLARED: u8 = 200;
    /// What a search in the array of the extension gives, whatever it searched for.
    pub const SEARCH: u8 = 201;
    /// That a namespace is there now.
    pub const GAINED: u8 = 202;
    /// That a namespace is not there any more, or not in this module.
    pub const LOST: u8 = 203;
}

/// What a compile used.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Uses {
    /// These keys.
    Keys(Used),
    /// It asked something that no key stands for, so all that it saw counts.
    All(&'static str),
}

/// The names that Lean derives from each constant that it compiles, and asks for with it. A record holds the constant's name
/// alone for them, and so do the keys here: a declaration whose name ends so gives a key under the name without that end.
const DERIVED: [&str; 3] = ["_sunfold", "_unsafe_rec", "casesOn"];

/// The number of a kind of keys: of which kind and field, whether it is read as code, and of which extension.
fn number(kind: u8, field: u8, is_code: bool, first: u64) -> u64 {
    mix(mix(u64::from(kind) << 16 | u64::from(field) << 8 | u64::from(is_code), 0x6c65_616e), first)
}

/// The prefix of the modules of which each compile asks whether there is one.
pub const LEAN: &str = "Lean";

/// Whether the first name of a question of this kind is an extension, which a section names once for all its keys.
fn is_by_extension(kind: u8) -> bool {
    [kind::ENTRY, kind::SCOPE, kind::MODULE_ENTRIES].contains(&kind)
}

/// Whether this version knows what the question asks (Lean's `QKind.fields` and `Selector`).
fn is_known(shape: &Shape) -> bool {
    let fields: &[u8] = match shape.kind {
        // Of a constant: what it means, all of it, its value, and its type.
        kind::CONST => &[1, 2, 3, 4],
        kind::ENTRY => &[field::NONE, field::PROVIDERS, field::FIND, field::CONTAINS],
        kind::EXTRA => &[field::NONE, field::DECLARATION],
        kind::MODULE => &[field::NONE, field::IS_MODULE],
        kind::MODULES => &[field::NONE, field::IMPORT_ALL],
        kind::MODULES_UNDER => &[field::ANY, field::LIST],
        kind::CONST..=kind::EXTRA | kind::MODULE_PLACE | kind::MODULE_ORDER | kind::TOOLCHAIN | kind::CONFLICTS => {
            &[field::NONE]
        }
        _ => &[],
    };
    fields.contains(&shape.field) && shape.through <= through::IR
}

/// What the compile with this record used, for a file without the `module` header.
///
/// Three things are not in it, since each is a question of its own, and who calls this has to ask them for each module: which Lean
/// compiles, whether the import refuses two declarations of one name, and whether there is a module of Lean's own below it.
pub fn used(keys: &Keys) -> Result<Uses> {
    let mut groups: Vec<Group> = vec![(vec![number(kind::INITS, field::NONE, false, ANONYMOUS)], vec![0])];
    let mut list = false;
    let lean = with_last(ANONYMOUS, LEAN);
    for section in keys.sections.iter().filter(|section| !section.keys.is_empty()) {
        let first = hash(section.first)?;
        // The kinds for each text that is added to the names.
        let mut kinds: BTreeMap<&str, Vec<u64>> = BTreeMap::new();
        let mut namespaces: Vec<&str> = Vec::new();
        for shape in &section.shapes {
            let derived = DERIVED.iter().find(|last| **last == shape.last);
            // Another text is added to each name of the section.
            let to = kinds.entry(if derived.is_some() { "" } else { shape.last }).or_default();
            let is_code = shape.through == through::IR;
            let with = |first| derived.map_or(first, |last| with_last(first, last));
            let mut push = |kind, field, first| to.push(number(kind, field, is_code, with(first)));
            if !is_known(shape) {
                return Ok(Uses::All("it asked something that this version does not know"));
            }
            match shape.kind {
                // No module is exported to a file without the header, so this has no answer.
                _ if shape.through == through::PUBLIC => {}
                kind::MODULES => {
                    list = true;
                    push(kind::MODULES, field::NONE, ANONYMOUS);
                }
                kind::MODULE_PLACE | kind::MODULE_ORDER => list = true,
                // Each compile asks whether there is a module of Lean's own. That is a part of what the plug-in says of all
                // that is below a module, so it is no question of its own here.
                kind::MODULES_UNDER if shape.field == field::ANY && section.keys.iter().all(|key| key == lean) => {}
                kind::MODULE | kind::MODULES_UNDER => push(shape.kind, shape.field, ANONYMOUS),
                // Both are questions of their own for each module.
                kind::TOOLCHAIN | kind::CONFLICTS => {}
                kind::INDEX => return Ok(Uses::All("it searched an index")),
                kind::CONST => {
                    push(kind::CONST, shape.field, ANONYMOUS);
                    push(more::DECLARED, field::NONE, ANONYMOUS);
                }
                kind::RESOLVE => push(more::DECLARED, field::NONE, ANONYMOUS),
                kind::NAMESPACE => namespaces.push(shape.last),
                kind::ENTRY => {
                    push(kind::ENTRY, shape.field, first);
                    match shape.field {
                        field::PROVIDERS => push(kind::ENTRY, field::NONE, first),
                        // It looks in the module that declares the name.
                        _ => to.push(number(more::DECLARED, field::NONE, false, with(ANONYMOUS))),
                    }
                    if [field::FIND, field::CONTAINS].contains(&shape.field) {
                        groups.push((vec![number(more::SEARCH, field::NONE, is_code, ANONYMOUS)], vec![first]));
                    }
                }
                kind if is_by_extension(kind) => push(kind, shape.field, first),
                kind::INITS => {}
                _ => push(shape.kind, shape.field, ANONYMOUS),
            }
        }
        let names = |last: &str| -> Vec<u64> {
            let whole = |key| {
                if last.is_empty() { key } else { with_last(key, last) }
            };
            section.keys.iter().map(whole).collect()
        };
        for (last, kinds) in kinds.into_iter().filter(|(_, kinds)| !kinds.is_empty()) {
            groups.push((kinds, names(last)));
        }
        for last in namespaces {
            // An answer is `public`, `private` or that there is none. Two names with one hash can have two of them.
            let (mut gained, mut lost) = (Vec::new(), Vec::new());
            for name in names(last) {
                let (public, private) = (keys.public.has(name), keys.private.has(name));
                if public || private {
                    lost.push(name);
                }
                if public || !private {
                    gained.push(name);
                }
            }
            let both = [(more::GAINED, gained), (more::LOST, lost)];
            groups.extend(both.map(|(kind, names)| (vec![number(kind, field::NONE, false, ANONYMOUS)], names)));
        }
    }
    Ok(Uses::Keys(Used { keys: groups, list }))
}

/// The extensions in whose arrays this compile searched.
pub fn searched(keys: &Keys) -> Result<Vec<u64>> {
    let is_search = |shape: &Shape| shape.kind == kind::ENTRY && [field::FIND, field::CONTAINS].contains(&shape.field);
    let sections =
        keys.sections.iter().filter(|section| !section.keys.is_empty() && section.shapes.iter().any(is_search));
    sections.map(|section| hash(section.first)).collect()
}

/// Keys in the making.
#[derive(Default)]
struct Given {
    names: HashMap<u64, Vec<u64>>,
}

impl Given {
    /// Adds this name under a kind. What the interpreter reads of a module is read as code alone, and all else as both.
    fn add(&mut self, view: u8, kind: u8, field: u8, first: u64, name: u64) {
        // Who declares a name, and which names there are, is also asked of the code of a module.
        let is_of_both = view != view::IR || [more::DECLARED, kind::ALL_RESOLVED].contains(&kind);
        let as_what: &[bool] = if is_of_both { &[false, true] } else { &[true] };
        for is_code in as_what {
            self.names.entry(number(kind, field, *is_code, first)).or_default().push(name);
        }
    }

    /// The same for a name that a compile can have asked for by the constant from which Lean derives it.
    fn add_name(&mut self, view: u8, kind: u8, field: u8, first: u64, name: &Split) {
        self.add(view, kind, field, first, name.whole);
        if let Some(last) = name.last.filter(|last| DERIVED.contains(last)) {
            self.add(view, kind, field, with_last(first, last), name.front);
        }
    }

    /// Adds the keys of what a compile is told of a module of its closure, by the hashes of the beginnings of its name.
    fn member(&mut self, beginnings: &[u64]) {
        let name = *beginnings.last().expect("the anonymous one is there");
        self.add(view::PLAIN, kind::MODULE, field::NONE, ANONYMOUS, name);
        self.add(view::PLAIN, kind::MODULES, field::NONE, ANONYMOUS, 0);
        beginnings.iter().for_each(|one| self.add(view::PLAIN, kind::MODULES_UNDER, field::LIST, ANONYMOUS, *one));
    }

    /// Adds the key of an item whose answer is not the one that it was.
    fn item(&mut self, view: u8, key: &Key, then: Option<Digest>, now: Option<Digest>) -> Result<()> {
        let all = if key.name.is_empty() { Split { whole: 0, front: 0, last: None } } else { split(key.name)? };
        let name = all.whole;
        let first = if is_by_extension(key.kind) { hash(key.first)? } else { ANONYMOUS };
        match key.kind {
            kind::RESOLVE => {
                self.add_name(view, more::DECLARED, field::NONE, ANONYMOUS, &all);
                self.add(view, kind::ALL_RESOLVED, field::NONE, ANONYMOUS, 0);
            }
            kind::NAMESPACE => {
                if then.is_some() {
                    self.add(view, more::LOST, field::NONE, ANONYMOUS, name);
                }
                if now.is_some() {
                    self.add(view, more::GAINED, field::NONE, ANONYMOUS, name);
                }
            }
            kind::EXTRA if key.field == field::DECLARATION => {
                let module = hash(key.first)?;
                self.add(view, key.kind, key.field, ANONYMOUS, mix(mix(7, module), name));
            }
            kind::SPEC => {
                let words = key.words.as_chunks::<8>().0.iter().map(|word| u64::from_le_bytes(*word));
                self.add(view, key.kind, key.field, ANONYMOUS, words.fold(0, mix));
            }
            _ => {
                self.add_name(view, key.kind, key.field, first, &all);
                // The answer about all constants has two of the four digests of each.
                if key.kind == kind::CONST && key.field <= 2 {
                    self.add(view, kind::ALL_CONSTS, field::NONE, ANONYMOUS, 0);
                }
            }
        }
        Ok(())
    }

    fn groups(self) -> Vec<Group> {
        // Kinds with the same names make one group.
        let mut kinds: BTreeMap<Vec<u64>, Vec<u64>> = BTreeMap::new();
        for (kind, mut names) in self.names {
            names.sort_unstable();
            names.dedup();
            kinds.entry(names).or_default().push(kind);
        }
        kinds.into_iter().map(|(names, kinds)| (kinds, names)).collect()
    }
}

/// The views of a module that a file without the `module` header reads.
fn views(contrib: &Contrib) -> &'static [u8] {
    if contrib.head.is_module() { &[view::PRIVATE, view::IR] } else { &[view::PLAIN] }
}

/// A row of an initializer: the declaration, what makes it, their digests, and whether it is `meta`.
type Row<'a> = (Name<'a>, Name<'a>, Digest, Digest, u8);

/// The rows of initializers that an importer runs (`Contrib.initsRows`).
fn inits<'a>(contrib: &Contrib<'a>) -> Vec<Row<'a>> {
    let of = |view| contrib.inits.iter().filter(move |one| one.view == view).map(|one| one.row);
    let mut rows: Vec<Row> = Vec::new();
    for view in views(contrib) {
        let is_new = |row: &Row| !rows.iter().any(|other| (other.0, other.1) == (row.0, row.1));
        let more: Vec<Row> = of(*view).filter(is_new).collect();
        rows.extend(more);
    }
    rows
}

/// Reads a contribution whose compile vouches for it.
fn read(bytes: &[u8]) -> Result<Contrib<'_>> {
    let contrib = contrib::read(bytes)?;
    if contrib.head.flags & flag::COMPLETE == 0 {
        return Err(Error::new("its compile did not see all that it gives"));
    }
    Ok(contrib)
}

/// Under which keys two contributions of a module give something else to a file without the `module` header. `None` is for a
/// module that is not there. An error means that nobody can say it.
pub fn differs(then: Option<&[u8]>, now: Option<&[u8]>) -> Result<Vec<Group>> {
    let (then, now) = (then.map(read).transpose()?, now.map(read).transpose()?);
    let mut given = Given::default();
    if cfg!(feature = "blind") {
        return Ok(given.groups());
    }
    match (&then, &now) {
        // A file that got or lost the header is another module.
        (Some(one), Some(other)) if one.head.is_module() != other.head.is_module() => {
            compare(&mut given, then.as_ref(), None)?;
            compare(&mut given, None, now.as_ref())?;
        }
        _ => compare(&mut given, then.as_ref(), now.as_ref())?,
    }
    Ok(given.groups())
}

/// Under which keys a module gives something else to such a file when the import line that leads to it first gets `meta` or
/// loses it ([`crate::lists::seen`]). Nothing else hangs on that.
pub fn line_differs(module: &str, then_meta: bool, now_meta: bool) -> Result<Vec<Group>> {
    let mut given = Given::default();
    if then_meta != now_meta {
        given.member(&prefixes_of_text(module)?);
    }
    Ok(given.groups())
}

/// What these items answer, by view and key.
fn by_key<'a>(items: impl Iterator<Item = &'a Item<'a>>) -> Result<HashMap<(u8, Key<'a>), Digest>> {
    let mut all = HashMap::new();
    for item in items {
        if all.insert((item.view, item.key), item.digest).is_some() {
            return Err(Error::new("it says one key twice"));
        }
    }
    Ok(all)
}

fn compare<'a>(given: &mut Given, then: Option<&'a Contrib<'a>>, now: Option<&'a Contrib<'a>>) -> Result<()> {
    let Some(one) = then.or(now) else {
        return Ok(());
    };
    let views = views(one);
    // The views with one digest in both. They have the same in both.
    let mut same: Vec<u8> = Vec::new();
    if let (Some(then), Some(now)) = (then, now) {
        let digest = |of: &Contrib, view| of.head.view(view).filter(|digest| *digest != UNVOUCHED);
        let made = |of: &Contrib| of.head.flags & flag::RECONSTRUCTED;
        let is_same = |view: &u8| digest(then, *view).is_some() && digest(then, *view) == digest(now, *view);
        same.extend(views.iter().filter(|view| made(then) == made(now) && is_same(view)));
    } else {
        let beginnings = prefixes(one.head.module)?;
        given.member(&beginnings);
        given.add(view::PLAIN, kind::MODULE, field::IS_MODULE, ANONYMOUS, hash(one.head.module)?);
        for name in beginnings {
            given.add(view::PLAIN, kind::MODULES_UNDER, field::ANY, ANONYMOUS, name);
        }
    }
    // A digest that stands for other rows than these says nothing, and then nobody can say what else changed.
    let is_other = |view: &u8| {
        if same.contains(view) { Err(Error::new("a view has other rows under the same digest")) } else { Ok(()) }
    };
    let items =
        |of: Option<&'a Contrib<'a>>| of.into_iter().flat_map(|of| &of.items).filter(|item| views.contains(&item.view));
    let mut left = by_key(items(then))?;
    for ((view, key), digest) in by_key(items(now))? {
        let before = left.remove(&(view, key));
        if before != Some(digest) {
            is_other(&view)?;
        }
        // Nothing vouches for what stands under this one, so nobody can say that it is the same.
        if before != Some(digest) || digest == UNVOUCHED {
            given.item(view, &key, before, Some(digest))?;
        }
    }
    // With the feature `planted` this program forgets what is lost, for a test that has to find that.
    for ((view, key), digest) in left.iter().filter(|_| !cfg!(feature = "planted")) {
        is_other(view)?;
        given.item(*view, key, Some(*digest), None)?;
    }
    for contrib in [then, now].into_iter().flatten() {
        let is_read = |view: &u8| views.contains(view) && !same.contains(view);
        for (view, extension) in contrib.unsearched.iter().filter(|(view, _)| is_read(view)) {
            let name = hash(extension)?;
            given.add(*view, more::SEARCH, field::NONE, ANONYMOUS, name);
        }
    }
    let (rows_then, rows_now) = (then.map(inits).unwrap_or_default(), now.map(inits).unwrap_or_default());
    if rows_then != rows_now && same.len() == views.len() {
        return Err(Error::new("its views have other initializers under the same digests"));
    }
    let is_vouched = |of: Option<&Contrib>| of.is_none_or(|of| !has_unvouched_inits(of));
    if rows_then != rows_now || !is_vouched(then) || !is_vouched(now) {
        given.add(view::PLAIN, kind::INITS, field::NONE, ANONYMOUS, 0);
    }
    Ok(())
}

fn has_unvouched_inits(of: &Contrib) -> bool {
    inits(of).iter().any(|(_, _, one, by, _)| *one == UNVOUCHED || *by == UNVOUCHED)
}

/// The keys under which a module gives something that nothing vouches for. A compile that used one of them is never kept: what
/// stands there can change, and no digest shows it.
pub fn unvouched(contrib: &[u8]) -> Result<Vec<Group>> {
    let contrib = read(contrib)?;
    let views = views(&contrib);
    let mut given = Given::default();
    for item in contrib.items.iter().filter(|item| item.digest == UNVOUCHED && views.contains(&item.view)) {
        given.item(item.view, &item.key, None, Some(item.digest))?;
    }
    for (view, extension) in contrib.unsearched.iter().filter(|(view, _)| views.contains(view)) {
        // A search looks in the array of the module that declares the name.
        let first = hash(extension)?;
        for (_, name) in &contrib.given {
            let name = split(name)?;
            for field in [field::FIND, field::CONTAINS] {
                given.add_name(*view, kind::ENTRY, field, first, &name);
            }
        }
    }
    if has_unvouched_inits(&contrib) {
        given.add(view::PLAIN, kind::INITS, field::NONE, ANONYMOUS, 0);
    }
    Ok(given.groups())
}
