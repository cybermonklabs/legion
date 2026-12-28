"""Copies the engine to `planted/`, with faults that `PLANT=<name>` switches on. Without it the copy is the engine."""

import pathlib
import shutil

import sys

FROM = pathlib.Path(sys.argv[1])
TO = pathlib.Path(sys.argv[2])

# file, what stands there once, what stands there then
FAULTS = [
    # wrong keeps
    ("today.rs", "        let is_there = match &layer.found.back {\n", '        if crate::plant("layer") {\n            return true;\n        }\n        let is_there = match &layer.found.back {\n'),
    ("today.rs", "    pub fn begin(&mut self, now: Moment, ended: u64) {\n", '    pub fn begin(&mut self, now: Moment, ended: u64) {\n        if crate::plant("stale") && self.began.is_some() {\n            return;\n        }\n'),
    ("engine.rs", "        if outputs.values().all(is_there) {\n", '        if crate::plant("in_place") || outputs.values().all(is_there) {\n'),
    ("engine.rs", "                && !self.world.has(path, content)\n            {\n",
     '                && !crate::plant("in_place")\n                && !self.world.has(path, content)\n            {\n'),
    ("engine.rs", "self.standpoint.is_some() && self.standpoint == record.standpoint\n",
     'self.standpoint.is_some() && (crate::plant("standpoint") || self.standpoint == record.standpoint)\n'),
    ("engine.rs", "        if let Complete::No(why) = &record.complete {\n",
     '        if let Complete::No(why) = &record.complete\n            && !crate::plant("incomplete")\n        {\n'),
    ("engine.rs", "self.notes(&asked, &[])?;", 'self.notes(&asked, if crate::plant("parts") { &parts } else { &[] })?;'),
    ("engine.rs", "            Complete::Unsaid if asks_all => Complete::Yes,\n",
     '            Complete::Unsaid if asks_all => Complete::Yes,\n            Complete::No(_) if asks_all && crate::plant("skip") => Complete::Yes,\n'),
    ("world.rs", "    pub fn since(&self, question: &Question, moment: Moment, is_known: bool) -> Since {\n",
     '    pub fn since(&self, question: &Question, moment: Moment, is_known: bool) -> Since {\n        if crate::plant("since") {\n            return Since::Same;\n        }\n'),
    ("world.rs", "        match root.try_lock() {\n", '        if crate::plant("lock") {\n            return Ok(root);\n        }\n        match root.try_lock() {\n'),
    ("engine.rs", "                Since::Same if !is_other => {}\n", '                _ if crate::plant("again") => {}\n                Since::Same if !is_other => {}\n'),
    ("engine.rs", "            needs.zip(turn).is_some_and(|(needs, turn)| needs < turn)\n",
     '            (crate::plant("late") || needs.zip(turn).is_some_and(|(needs, turn)| needs < turn))\n'),
    ("engine.rs", "Some((Since::CannotTell, _)) if is_said(note) => {}\n", 'Some((Since::CannotTell, _)) if is_said(note) || crate::plant("known") => {}\n'),
    ("engine.rs", "Some(Since::CannotTell) if !is_list && !is_said(note) => {\n", 'Some(Since::CannotTell) if !is_list && !is_said(note) && !crate::plant("known") => {\n'),
    ("engine.rs", "    fn doubt(&self, held: &Held, note: NoteNo, is_before: bool) -> Option<(Since, String)> {\n",
     '    fn doubt(&self, held: &Held, note: NoteNo, is_before: bool) -> Option<(Since, String)> {\n        if crate::plant("race") || crate::plant("doubt") {\n            return None;\n        }\n'),
    ("engine.rs", "    fn changed(&mut self, unit: &str, seen: &mut HashMap<(u64, bool), Map<Key, Since>>) -> Map<Key, Since> {\n",
     '    fn changed(&mut self, unit: &str, seen: &mut HashMap<(u64, bool), Map<Key, Since>>) -> Map<Key, Since> {\n        if crate::plant("race") {\n            return Map::default();\n        }\n'),
    ("world.rs", "        if let Some((_, content)) = self.seen.borrow().get(path).filter(|(seen, _)| *seen == stamp) {\n",
     '        let same = |seen: &Stamp| *seen == stamp || crate::plant("stamp") && seen.file == stamp.file && seen.size == stamp.size;\n'
     "        if let Some((_, content)) = self.seen.borrow().get(path).filter(|(seen, _)| same(seen)) {\n"),
    ("world.rs", '        return Ok(digest(Object::File(path))? + if runs(&there) { " x" } else { "" });\n',
     '        return Ok(digest(Object::File(path))? + if runs(&there) && !crate::plant("x") { " x" } else { "" });\n'),
    ("world.rs", "            add(&mut list, &name);\n            add(&mut list, kind(entry.file_type()?).as_bytes());\n",
     '            if !crate::plant("dir") {\n                add(&mut list, &name);\n            }\n            add(&mut list, kind(entry.file_type()?).as_bytes());\n'),
    # damage, two engines, collect
    ("store.rs", "            return Ok(same);\n", '            return Ok(same || crate::plant("unchecked"));\n'),
    ("store.rs", "        if !object.exists() {\n            return Ok(false);\n",
     '        if !object.exists() {\n            return Ok(crate::plant("collected") && fs::write(path, "").is_ok());\n'),
    ("store.rs", "        let objects = self.sweep(\"objects\", |name, written| !named.contains(name) && written < day)?;\n",
     '        let all = crate::plant("collected");\n        let objects = self.sweep("objects", |name, written| all || !named.contains(name) && written < day)?;\n'),
    # Since 74be766e32a the store makes each scratch name in `scratch_in`, which the store's clock uses too.
    ("store.rs", '    dir.join(format!("{}-{number}", *ENGINE))\n',
     '    dir.join(format!("{}-{number}", if crate::plant("scratch") { "1" } else { &*ENGINE }))\n'),
    # needless runs and a false reason
    ("store.rs", "        &all[..all.len().min(LOOKED_AT)]\n", '        &all[..all.len().min(if crate::plant("one_record") { 1 } else { LOOKED_AT })]\n'),
    ("world.rs", "        let content = content(path, &mut |object| object.digest())?;\n",
     '        let mut content = content(path, &mut |object| object.digest())?;\n        if crate::plant("touch") {\n            content = format!("{} {content}", there.mtime_nsec());\n        }\n'),
    ("engine.rs", "changed.map(|(place, _)| *place).or(look.fails).map(|place| list[place])\n",
     'changed.map(|(place, _)| *place).or(look.fails).map(|place| list[if crate::plant("reason") { list.len() - 1 } else { place }])\n'),
]

if TO.exists():
    shutil.rmtree(TO)
# New file times (copy, not copy2): with the times of FROM, cargo can take the copy for the build that it made before.
shutil.copytree(FROM, TO, ignore=shutil.ignore_patterns("target"), copy_function=shutil.copy)
for name, before, after in FAULTS:
    path = TO / "src" / name
    text = path.read_text()
    assert text.count(before) == 1, (name, before, text.count(before))
    path.write_text(text.replace(before, after))
lib = TO / "src/lib.rs"
lib.write_text(
    lib.read_text()
    + '''
/// Whether this fault is switched on.
pub fn plant(name: &str) -> bool {
    static ON: std::sync::OnceLock<String> = std::sync::OnceLock::new();
    ON.get_or_init(|| std::env::var("PLANT").unwrap_or_default()) == name
}
'''
)
print(len(FAULTS), "places changed")
