//! Modules at random, what a compile is told of them, and what the engine compares of two such worlds.

use super::{Asked, Constant, Init, Merge, Module, Question, Rows, digest, plain, with_header};
use incremental::facts::Facts;
use incremental::message::{Answer, Group, Question as Named, Seen};
use incremental::views::{Item, Keys, Pair, ViewNo, Views};
use leanplug::contrib::{ABSENT, UNVOUCHED, field, flag, kind, view};
use leanplug::dec::Digest;
use leanplug::graph::{Edge, Node};
use leanplug::keys::{self, through};
use leanplug::lists;
use leanplug::project::hex;
use leanplug::rule::{self, Uses};
use sha2::{Digest as _, Sha256};
use std::collections::BTreeMap;
use std::fmt::Debug;

/// The other ways in which a compile reads something, beside those of [`through`].
pub const PRIVATE: u8 = 2;
pub const PROVIDER: u8 = 3;
pub const LOADED: u8 = 4;

/// The modules that a world can have. Each imports only such as stand before it.
const MODULES: [&str; 6] = ["Init", "Lib.Set", "N", "N.A", "N.B", "E"];
/// So many of them are of the toolchain, which is the same in all worlds.
const TOOLCHAIN: usize = 2;
pub const NAMES: [&str; 7] = ["x", "y", "n.x", "x._sunfold", "x.casesOn", "n.x._unsafe_rec", "z.1"];
pub const NAMESPACES: [&str; 3] = ["n", "x", "z"];
pub const EXTENSIONS: [&str; 2] = ["e", "f"];
const WORDS: [[u64; 2]; 2] = [[1, 2], [2, 1]];

/// Numbers that look like chance and are the same in each run (SplitMix64).
pub struct Chance(pub u64);

impl Chance {
    pub fn number(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut mixed = self.0;
        mixed = (mixed ^ mixed >> 30).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        mixed = (mixed ^ mixed >> 27).wrapping_mul(0x94d0_49bb_1331_11eb);
        mixed ^ mixed >> 31
    }

    pub fn below(&mut self, count: usize) -> usize {
        (self.number() % count as u64) as usize
    }

    /// Yes once in so many times.
    pub fn once_in(&mut self, count: usize) -> bool {
        self.below(count) == 0
    }

    pub fn of<T: Copy>(&mut self, all: &[T]) -> T {
        all[self.below(all.len())]
    }

    fn digest(&mut self) -> Digest {
        if self.once_in(60) { UNVOUCHED } else { digest(self.below(3) as u64) }
    }
}

/// Modules by their names, and one more that imports some of them and compiles.
#[derive(Clone, Debug)]
pub struct World {
    pub modules: BTreeMap<&'static str, Module>,
    pub imports: Vec<(String, u8)>,
}

/// An answer: what each module gives to it, in the order in which they are loaded.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Told(pub Vec<String>);

impl Told {
    pub fn is_vouched(&self) -> bool {
        !self.0.iter().any(|one| one.contains(&format!("{UNVOUCHED:?}")))
    }
}

fn constant(chance: &mut Chance) -> Constant {
    if chance.once_in(4) {
        return Constant::compiled();
    }
    let mut constant = Constant::definition(chance.below(3) as u64);
    constant.kinds = chance.of(&[1, 1, 3]);
    constant.digests[chance.below(4)] = chance.digest();
    if chance.once_in(3) {
        constant.merge = Some(Merge { kind: 1, key: digest(9), head: None, arity: None });
    }
    constant
}

/// Changes or adds one thing that a view gives.
fn give(rows: &mut Rows, chance: &mut Chance) {
    let (name, extension) = (chance.of(&NAMES).to_owned(), chance.of(&EXTENSIONS).to_owned());
    let of = chance.digest();
    match chance.below(16) {
        0..=2 => drop(rows.constants.insert(name, constant(chance))),
        3 => drop(rows.namespaces.insert(chance.of(&NAMESPACES).to_owned())),
        4 | 5 => {
            let found = chance.once_in(3).then(|| chance.digest());
            rows.entries.insert((extension, name), (of, found));
        }
        6 => drop(rows.arrays.insert(extension, !chance.once_in(4))),
        7 => drop(rows.scopes.insert((extension, chance.of(&NAMESPACES).to_owned()), of)),
        8 => drop(rows.module_entries.insert(extension, of)),
        9 => drop(rows.instances.insert(name, of)),
        10 => drop(rows.code.insert(name, of)),
        11 => drop(rows.specializations.insert(chance.of(&WORDS), of)),
        12 => drop(rows.whole.insert(extension, of)),
        13 => rows.tables = Some(of),
        14 => {
            let init: Init = (format!("{name}.make"), of, chance.digest(), chance.once_in(2));
            rows.inits.insert(name, init);
        }
        _ => rows.header = Some(of),
    }
}

/// Takes away one thing, where there is something of the kind that chance names.
fn take(rows: &mut Rows, chance: &mut Chance) {
    fn one<K: Clone + Ord, V>(from: &mut BTreeMap<K, V>, chance: &mut Chance) {
        if let Some(key) = from.keys().nth(chance.below(from.len().max(1))).cloned() {
            from.remove(&key);
        }
    }
    match chance.below(14) {
        0..=2 => one(&mut rows.constants, chance),
        3 => drop(rows.namespaces.pop_first()),
        4 => one(&mut rows.entries, chance),
        5 => one(&mut rows.arrays, chance),
        6 => one(&mut rows.scopes, chance),
        7 => one(&mut rows.module_entries, chance),
        8 => one(&mut rows.instances, chance),
        9 => one(&mut rows.code, chance),
        10 => one(&mut rows.specializations, chance),
        11 => one(&mut rows.whole, chance),
        12 => one(&mut rows.inits, chance),
        _ if chance.once_in(2) => rows.tables = None,
        _ => rows.header = None,
    }
}

/// Lets a file without the header get it, or the other way round.
fn flip(module: &mut Module, chance: &mut Chance) {
    module.flags ^= flag::MODULE;
    if module.is_module() {
        let all = module.views.remove(&view::PLAIN).expect("each file has a view");
        let mut code = Rows::default();
        (0..chance.below(6)).for_each(|_| give(&mut code, chance));
        module.views = BTreeMap::from([(view::EXPORTED, Rows::default()), (view::PRIVATE, all), (view::IR, code)]);
    } else {
        let all = module.views.remove(&view::PRIVATE).expect("each file has a view");
        module.views = BTreeMap::from([(view::PLAIN, all)]);
    }
}

/// An import line at random, to a module that stands before this one.
fn line(before: usize, chance: &mut Chance) -> (String, u8) {
    (MODULES[chance.below(before)].to_owned(), chance.of(&[2, 2, 6]))
}

impl World {
    pub fn new(chance: &mut Chance) -> Self {
        let mut modules = BTreeMap::new();
        for (at, name) in MODULES.into_iter().enumerate() {
            let mut module = plain(name, |_| {});
            if chance.once_in(3) {
                flip(&mut module, chance);
            }
            for rows in module.views.values_mut() {
                (0..chance.below(16)).for_each(|_| give(rows, chance));
            }
            module.imports = (0..chance.below(3).min(at)).map(|_| line(at, chance)).collect();
            modules.insert(name, module);
        }
        let imports = (0..=chance.below(3)).map(|_| line(MODULES.len(), chance)).collect();
        Self { modules, imports }
    }

    /// The compile imports the module `N.A` alone, which has the header or not. No module gives anything.
    pub fn of_one(is_module: bool) -> Self {
        let mut modules: BTreeMap<_, _> = MODULES.map(|name| (name, plain(name, |_| {}))).into();
        if is_module {
            modules.insert("N.A", with_header("N.A", |_| {}, |_| {}));
        }
        Self { modules, imports: vec![("N.A".to_owned(), 2)] }
    }

    /// Two worlds in which the one import of the compile imports the same two modules, in one order and in the other.
    pub fn swapped(chance: &mut Chance) -> (Self, Self) {
        let mut then = Self::new(chance);
        then.imports = vec![("E".to_owned(), 2)];
        then.modules.get_mut("N.B").expect("it is there").imports.retain(|(name, _)| name != "N.A");
        let mut line = |name: &str| (name.to_owned(), chance.of(&[2, 6]));
        let lines = vec![line("N.A"), line("N.B")];
        let mut now = then.clone();
        then.modules.get_mut("E").expect("it is there").imports = lines.clone();
        now.modules.get_mut("E").expect("it is there").imports = lines.into_iter().rev().collect();
        (then, now)
    }

    /// Changes something in one module of the project. With `loses` it can also take something away.
    pub fn change(&mut self, chance: &mut Chance, loses: bool) {
        let at = TOOLCHAIN + chance.below(MODULES.len() - TOOLCHAIN);
        let module = self.modules.get_mut(MODULES[at]).expect("it is there");
        let count = module.imports.len();
        match chance.below(if loses { 16 } else { 10 }) {
            0 => module.imports.insert(chance.below(count + 1), line(at, chance)),
            1 if count > 1 => module.imports.swap(0, count - 1),
            2 if count > 0 => module.imports[chance.below(count)].1 ^= 4,
            3 if !module.is_module() => flip(module, chance),
            10 if count > 0 => drop(module.imports.remove(chance.below(count))),
            11 => flip(module, chance),
            12.. => {
                let views: Vec<u8> = module.views.keys().copied().collect();
                let rows = module.views.get_mut(&chance.of(&views)).expect("it is there");
                (0..=chance.below(4)).for_each(|_| take(rows, chance));
            }
            _ => {
                let views: Vec<u8> = module.views.keys().copied().collect();
                give(module.views.get_mut(&chance.of(&views)).expect("it is there"), chance);
            }
        }
    }

    /// The modules that Lean loads for the compile, in its order, each with whether the line that led to it first has `meta`.
    pub fn loaded(&self) -> Vec<(&Module, bool)> {
        fn walk<'a>(world: &'a World, lines: &[(String, u8)], met: &mut Vec<String>, to: &mut Vec<(&'a Module, bool)>) {
            for (name, flags) in lines {
                if !met.contains(name) {
                    met.push(name.clone());
                    let module = &world.modules[name.as_str()];
                    walk(world, &module.imports, met, to);
                    to.push((module, flags & 4 != 0));
                }
            }
        }
        let mut to = Vec::new();
        walk(self, &self.imports, &mut Vec::new(), &mut to);
        to
    }

    /// What the compile is told. It has all that Lake compares, and also what stands behind the first that gives an answer
    /// where that one alone counts ([`World::told_first`]).
    pub fn told(&self, of: &Question) -> Told {
        let loaded = self.loaded();
        let name = of.whole();
        let place = |module: &str| loaded.iter().position(|(one, _)| one.name == module);
        let member = |(module, is_meta): &(&Module, bool)| format!("{} {is_meta} {}", module.name, module.is_module());
        let row = |what: &dyn Fn(&Module, &Rows) -> Option<String>| {
            let views = loaded.iter().filter_map(|(module, _)| Some((*module, seen(module, of.through)?)));
            views.filter_map(|(module, rows)| Some(format!("{}: {}", module.name, what(module, rows)?))).collect()
        };
        let two = (of.first.clone(), name.clone());
        let all: Vec<String> = match of.kind {
            kind::CONST => row(&|_, rows| {
                let constant = rows.constants.get(&name)?;
                let said = (constant.kinds, constant.digests[usize::from(of.field) - 1]);
                Some(format!("{said:?}"))
            }),
            kind::RESOLVE => row(&|module, rows| kinds(module, rows, of.through, &name).as_ref().map(said)),
            kind::NAMESPACE => {
                let is_there = !row(&|_, rows| rows.namespaces.get(&name).map(said)).is_empty();
                is_there.then(|| "private".to_owned()).into_iter().collect()
            }
            kind::ENTRY if of.field == field::PROVIDERS => {
                row(&|_, rows| rows.entries.get(&two).map(|one| said(&one.0)))
            }
            kind::ENTRY => {
                let holds = |(module, _): &&(&Module, bool)| {
                    seen(module, PROVIDER).is_some_and(|rows| kinds(module, rows, PROVIDER, &name).is_some())
                };
                let provider = loaded.iter().find(holds).and_then(|(module, _)| seen(module, of.through));
                provider.and_then(|rows| entry(rows, &two, of.field)).into_iter().collect()
            }
            kind::SCOPE => row(&|_, rows| rows.scopes.get(&two).map(said)),
            kind::MODULE_ENTRIES => {
                row(&|module, rows| rows.module_entries.get(&of.first).filter(|_| module.name == name).map(said))
            }
            kind::HEADER => row(&|module, rows| rows.header.filter(|_| module.name == name).as_ref().map(said)),
            kind::INSTANCES => row(&|_, rows| rows.instances.get(&name).map(said)),
            kind::CODE => row(&|_, rows| rows.code.get(&name).map(said)),
            kind::SPEC => row(&|_, rows| rows.specializations.get(&of.words[..]).map(said)),
            kind::WHOLE => row(&|_, rows| rows.whole.get(&name).map(said)),
            kind::TABLES => row(&|_, rows| rows.tables.as_ref().map(said)),
            kind::ALL_CONSTS => row(&|_, rows| {
                let constants = rows.constants.iter().map(|(name, constant)| (name, &constant.digests[..2]));
                let constants: Vec<_> = constants.filter(|(_, digests)| digests[0] != ABSENT).collect();
                (!constants.is_empty()).then(|| said(&constants))
            }),
            kind::ALL_RESOLVED => row(&|module, rows| {
                let code = module.views.get(&view::IR).filter(|_| of.through == PROVIDER);
                let names = [Some(rows), code].map(|rows| {
                    let constants = rows.iter().flat_map(|rows| &rows.constants);
                    constants.map(|(name, constant)| (name, constant.kinds)).collect::<Vec<_>>()
                });
                names.iter().any(|names| !names.is_empty()).then(|| said(&names))
            }),
            kind::INITS => row(&|module, _| {
                let rows = seen(module, LOADED)?;
                let mut all: Vec<(&String, &Init)> = rows.inits.iter().collect();
                let code = module.views.get(&view::IR).into_iter().flat_map(|rows| &rows.inits);
                let more = code.filter(|(name, (by, ..))| rows.inits.get(*name).is_none_or(|one| one.0 != *by));
                all.extend(more);
                (!all.is_empty()).then(|| said(&all))
            }),
            kind::EXTRA if of.field == field::DECLARATION => row(&|module, rows| {
                let constant = rows.constants.get(&name).filter(|_| module.name == of.first)?;
                (constant.digests[0] != ABSENT).then(|| said(&constant.digests[0]))
            }),
            kind::EXTRA => row(&|module, rows| {
                let view = module.views.iter().find(|(_, one)| std::ptr::eq(*one, rows)).map(|(view, _)| *view);
                (module.name == name).then(|| said(&rows.digest(view.expect("it is one of them"))))
            }),
            kind::MODULE if of.field == field::IS_MODULE => {
                place(&name).map(|at| loaded[at].0.is_module().to_string()).into_iter().collect()
            }
            kind::MODULE => place(&name).map(|at| member(&loaded[at])).into_iter().collect(),
            kind::MODULES => loaded.iter().map(member).collect(),
            kind::MODULE_PLACE => place(&name).map(|at| at.to_string()).into_iter().collect(),
            kind::MODULE_ORDER => match (place(&of.first), place(&name)) {
                (Some(one), Some(other)) => vec![(one < other).to_string()],
                (one, other) => vec![format!("{} {}", one.is_some(), other.is_some())],
            },
            kind::MODULES_UNDER => {
                let is_under = |module: &str| {
                    let rest = module.strip_prefix(name.as_str());
                    name.is_empty() || rest.is_some_and(|rest| rest.is_empty() || rest.starts_with('.'))
                };
                let under = loaded.iter().filter(|(module, _)| is_under(&module.name));
                if of.field == field::LIST {
                    under.map(member).collect()
                } else {
                    under.map(|_| "one".to_owned()).take(1).collect()
                }
            }
            kind => unreachable!("nobody asks the kind {kind}"),
        };
        Told(all)
    }

    /// The same without what the compile was not told: of these kinds the first module that gives something is all, but for a
    /// constant that several declare.
    pub fn told_first(&self, of: &Question) -> Told {
        let Told(mut all) = self.told(of);
        let is_first = match of.kind {
            kind::CONST => all.iter().filter(|one| !one.contains(": (2,")).count() < 2,
            kind => [kind::RESOLVE, kind::CODE].contains(&kind),
        };
        all.truncate(if is_first { 1 } else { usize::MAX });
        Told(all)
    }

    /// The key record of a compile that asked these questions.
    pub fn asked(&self, questions: &[Question]) -> Vec<u8> {
        let namespaces = questions.iter().filter(|one| one.kind == kind::NAMESPACE && !self.told(one).0.is_empty());
        let private = namespaces.map(Question::whole).collect();
        Asked { questions: questions.iter().cloned().collect(), private, ..Asked::default() }.encode()
    }

    /// Whether the compile used something of a module for which nothing vouches, so that it is never kept.
    pub fn uses_unvouched(&self, asked: &[u8]) -> bool {
        let Uses::Keys(used) = rule::used(&keys::read(asked).unwrap()).unwrap() else { return true };
        let used = Keys::new(used.keys);
        let mut loaded = self.loaded().into_iter();
        loaded.any(|(module, _)| used.first_of(&rule::unvouched(&module.encode()).unwrap()).is_some())
    }

    /// The modules as the graph of a build has them, and the one that compiles behind them.
    fn nodes(&self) -> Vec<Node> {
        let place = |name: &str| MODULES.iter().position(|one| *one == name).expect("each is one of them");
        let edges = |lines: &[(String, u8)]| {
            let edge = |(name, flags): &(String, u8)| {
                let has = |flag: u8| flags & flag != 0;
                Edge { node: place(name), all: has(1), public: has(2), meta: has(4) }
            };
            lines.iter().map(edge).collect()
        };
        let node = |(at, name): (usize, &str)| {
            let module = &self.modules[name];
            let is_module = module.is_module();
            let of = (at >= TOOLCHAIN).then_some(at);
            Node { name: name.to_owned(), module: of, is_module, imports: edges(&module.imports), ..Node::default() }
        };
        let mut nodes: Vec<Node> = MODULES.into_iter().enumerate().map(node).collect();
        let (name, imports) = ("User".to_owned(), edges(&self.imports));
        nodes.push(Node { name, module: Some(nodes.len()), imports, ..Node::default() });
        nodes
    }

    /// The list of what the compile sees, as the plug-in gives it and the engine numbers it.
    fn list(&self, facts: &mut Facts, views: &mut Views) -> ViewNo {
        fn number(of: &(&World, Vec<Node>, Vec<bool>), at: usize, facts: &mut Facts, views: &mut Views) -> ViewNo {
            let (world, nodes, is_led) = of;
            let mut items = Vec::new();
            for seen in lists::seen(nodes, at, is_led, "toolchain") {
                items.push(match seen {
                    Seen::Got(question, answer) => Item::Note(facts.note(question, answer)),
                    Seen::Asked(Named::View(list)) => {
                        let at = nodes.iter().position(|node| lists::name_of(node) == list).expect("it is one of them");
                        Item::View(number(of, at, facts, views))
                    }
                    Seen::Asked(question) => {
                        let Named::Output(name, _) = &question else { panic!("{question:?}") };
                        let record = Sha256::digest(world.modules[name.as_str()].encode());
                        Item::Note(facts.note(question, Answer::Found(hex(&record))))
                    }
                });
            }
            views.number(facts, items)
        }
        let nodes = self.nodes();
        let (is_led, user) = (lists::led_by_meta(&nodes), nodes.len() - 1);
        number(&(self, nodes, is_led), user, facts, views)
    }
}

/// Keys, where they are known.
type Known = Option<Vec<Group>>;

/// What the plug-in says of all that is another thing in the second world.
#[derive(Default)]
pub struct Between {
    /// Under which keys each two answers differ, where that is known.
    pub pairs: Vec<Known>,
    /// The same of each that moved, as if it came, and of those that it passed.
    pub moved: Vec<(Known, Vec<Known>)>,
    /// Whether there is another list of modules.
    pub list: bool,
}

pub fn between(then: &World, now: &World) -> Between {
    let (mut facts, mut views) = (Facts::default(), Views::default());
    let (one, other) = (then.list(&mut facts, &mut views), now.list(&mut facts, &mut views));
    let set = views.changes(&facts, one, other);
    let changes = views.set(set);
    let differs = |(one, other): Pair| {
        let question = facts.question(one.or(other).expect("one of them has it"));
        let answer = |note: Option<u32>| note.map(|note| facts.notes.get(note).answer.clone());
        match question {
            Named::Own(kind, name) if kind == lists::LINE => {
                let is_meta = |note| answer(note) == Some(Answer::Found(lists::META.to_owned()));
                rule::line_differs(name, is_meta(one), is_meta(other)).ok()
            }
            Named::Own(_, name) | Named::Output(name, _) => {
                let record = |note: Option<u32>, world: &World| note.map(|_| world.modules[name.as_str()].encode());
                rule::differs(record(one, then).as_deref(), record(other, now).as_deref()).ok()
            }
            other => panic!("{other:?}"),
        }
    };
    let pairs = changes.pairs.iter().map(|pair| differs(views.pair(*pair))).collect();
    let comes = |note: &u32| differs((None, Some(*note)));
    let passed = |passed: u32| views.passed(passed).iter().map(comes).collect();
    let moved = changes.moved.iter().map(|(note, others)| (comes(note), passed(*others))).collect();
    Between { pairs, moved, list: changes.list }
}

impl Between {
    /// Whether the compile with this key record runs again (`Engine::fault_of` in `used.rs` of the engine).
    pub fn runs(&self, asked: &[u8]) -> bool {
        let Uses::Keys(used) = rule::used(&keys::read(asked).unwrap()).unwrap() else {
            return self.list || !self.pairs.is_empty();
        };
        let keys = Keys::new(used.keys);
        let meets = |pair: &Option<Vec<_>>| pair.as_ref().is_none_or(|groups| keys.first_of(groups).is_some());
        let moves = |(moved, passed): &(Known, Vec<Known>)| {
            let Some(names) = moved.as_ref().map(|groups| keys.names_of(groups)) else { return true };
            let has = |one: &Known| one.as_ref().is_none_or(|groups| keys.first_with(groups, &names).is_some());
            !names.is_empty() && passed.iter().any(has)
        };
        used.list && self.list || self.pairs.iter().any(meets) || self.moved.iter().any(moves)
    }
}

/// What a file without the header reads of a module in this way.
fn seen(module: &Module, way: u8) -> Option<&Rows> {
    match way {
        through::PUBLIC => None,
        through::IR if module.is_module() => module.views.get(&view::IR),
        _ if module.is_module() => module.views.get(&view::PRIVATE),
        _ => module.views.get(&view::PLAIN),
    }
}

fn said(what: &impl Debug) -> String {
    format!("{what:?}")
}

/// How a module declares a name. Who asks for the provider is also told of a name that only the code has.
fn kinds(module: &Module, rows: &Rows, way: u8, name: &str) -> Option<u8> {
    let of = |rows: &Rows| rows.constants.get(name).map(|constant| constant.kinds);
    of(rows).or_else(|| of(module.views.get(&view::IR).filter(|_| way == PROVIDER)?).map(|_| 2))
}

fn entry(rows: &Rows, of: &(String, String), field: u8) -> Option<String> {
    let entry = rows.entries.get(of);
    if field == field::NONE {
        return entry.map(|(all, _)| said(all));
    }
    if rows.listed().any(|(extension, is_answered)| *extension == of.0 && !is_answered) {
        return Some(said(&UNVOUCHED));
    }
    let (all, found) = entry.filter(|_| rows.arrays.contains_key(&of.0))?;
    Some(if field == field::FIND { said(&found.unwrap_or(*all)) } else { "yes".to_owned() })
}

/// All questions that a compile can ask of such a world and for which there is a key.
pub fn questions() -> Vec<Question> {
    let mut all = Vec::new();
    let names = NAMES.map(|name| (name, ""));
    let derived = ["_sunfold", "_unsafe_rec", "casesOn"].into_iter().flat_map(|last| [("x", last), ("n.x", last)]);
    for (name, last) in names.into_iter().chain(derived) {
        let mut ask = |question: Question| all.push(Question { last, ..question });
        for way in [through::PUBLIC, PRIVATE, PROVIDER, LOADED, through::IR] {
            (1..=4).for_each(|field| ask(Question::new(kind::CONST, field, way, name)));
            ask(Question::new(kind::RESOLVE, field::NONE, way, name));
        }
        for way in [LOADED, through::IR] {
            for field in [field::NONE, field::FIND, field::CONTAINS] {
                EXTENSIONS.iter().for_each(|one| ask(Question::new(kind::ENTRY, field, way, name).first(one)));
            }
        }
    }
    for way in [LOADED, through::IR] {
        for name in NAMES {
            all.extend([kind::INSTANCES, kind::CODE].map(|kind| Question::new(kind, field::NONE, way, name)));
            let providers = |one| Question::new(kind::ENTRY, field::PROVIDERS, way, name).first(one);
            all.extend(EXTENSIONS.map(providers));
            let extra = |module| Question::new(kind::EXTRA, field::DECLARATION, way, name).first(module);
            all.extend(MODULES.map(extra));
        }
        for extension in EXTENSIONS {
            all.push(Question::new(kind::WHOLE, field::NONE, way, extension));
            let of = |kind, name| Question::new(kind, field::NONE, way, name).first(extension);
            all.extend(NAMESPACES.map(|name| of(kind::SCOPE, name)));
            all.extend(MODULES.map(|name| of(kind::MODULE_ENTRIES, name)));
        }
        all.extend(
            WORDS.map(|words| Question { words: words.to_vec(), ..Question::new(kind::SPEC, field::NONE, way, "") }),
        );
        all.push(Question::new(kind::TABLES, field::NONE, way, ""));
        for module in MODULES {
            all.extend([kind::HEADER, kind::EXTRA].map(|kind| Question::new(kind, field::NONE, way, module)));
        }
    }
    all.extend(NAMESPACES.map(|name| Question::new(kind::NAMESPACE, field::NONE, LOADED, name)));
    all.push(Question::new(kind::INITS, field::NONE, through::IR, ""));
    for way in [PRIVATE, PROVIDER, LOADED, through::IR] {
        all.extend([kind::ALL_CONSTS, kind::ALL_RESOLVED].map(|kind| Question::new(kind, field::NONE, way, "")));
    }
    for module in MODULES {
        for (kind, field) in
            [(kind::MODULE, field::NONE), (kind::MODULE, field::IS_MODULE), (kind::MODULE_PLACE, field::NONE)]
        {
            all.push(Question::new(kind, field, through::LIST, module));
        }
        all.extend(MODULES.map(|one| Question::new(kind::MODULE_ORDER, field::NONE, through::LIST, module).first(one)));
    }
    for under in ["", "N", "N.A", "Lib"] {
        all.extend(
            [field::ANY, field::LIST].map(|field| Question::new(kind::MODULES_UNDER, field, through::LIST, under)),
        );
    }
    all.push(Question::new(kind::MODULES, field::NONE, through::LIST, ""));
    all
}
