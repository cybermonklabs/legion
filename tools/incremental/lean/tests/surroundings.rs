//! What Lean, Lake and a person around a build do, as the scripts with a real Lean show it, and what `leanplug` has to make of
//! it. Each test names the script and the case whose real behaviour its program stands in for (`programs/stand_in.rs`).
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::PathBuf;

mod project;

use project::{Project, built, names, others};

/// Sets this value at this place of what Lake says of the project (a JSON pointer).
fn set(project: &Project, at: &str, value: Value) {
    let file = project.0.join("root/project.json");
    let mut json: Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
    *json.pointer_mut(at).unwrap_or_else(|| panic!("nothing is at {at}")) = value;
    fs::write(file, json.to_string()).unwrap();
}

/// Builds it, and gives the modules that compiled and the units that ran, by the lines of its end.
fn ran(project: &Project) -> (Vec<String>, Vec<String>) {
    let (is_good, ran, _, [ends, said]) = project.try_with(&[]);
    assert!(is_good, "{said}");
    let units =
        ends.lines().filter_map(|line| line.strip_prefix("ran ")?.trim_start().split(": ").next()?.split(" (").next());
    (ran.into_keys().collect(), units.map(str::to_owned).collect())
}

/// A module runs out of heartbeats and goes on, and the module below it changes in a way that no key says. It compiles again:
/// where a limit is reached can hang on anything below it, and no record says what of that counted. One beside it is kept.
///
/// Real: `test/surroundings.py`, case `heartbeats` (`Garden.Tired` and `Garden.Plain`, "another proof below").
#[test]
fn a_module_that_ran_out_of_heartbeats_compiles_again_after_any_change_below_it() {
    let project = Project::new("heartbeats", "-- one\n", 3);
    project.write("Use.M1", "import Fast\nimport Use.M0\n-- runs out of heartbeats\n");
    project.write("Use.M2", "import Fast\nimport Use.M0\n");
    let (ran, _, said) = project.run_said();
    assert_eq!(ran.len(), 4, "all of them compile from nothing");
    let ran = project.run_after(|project| project.write("Use.M0", "import Fast\n-- another proof\n"));
    assert_eq!(names(&ran), ["Use.M0", "Use.M1"], "the one that ran out of heartbeats, and not the one beside it");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    let line = "1 modules compile again whenever something below them changes: it ran out of heartbeats";
    assert!(said.contains(line), "the first build says why: {said}");
}

/// A file with the `module` header compiles again whenever something below it changes, though what it imports gives the same to
/// it. A plain file beside it that imports the same is kept.
///
/// Real: the `module` files of the garden (`test/garden/Garden/Box/`), as `Lean.lean`'s records of them have it: the flag of
/// the header, and in `lakeside`'s header the import of a `module` file that is not `public`.
#[test]
fn a_file_with_the_module_header_compiles_again_after_any_change_below_it() {
    let project = Project::new("header", "-- one\n", 3);
    project.write("Use.M0", "module\n-- one\n");
    project.write("Use.M1", "module\nimport Use.M0\n");
    project.write("Use.M2", "import Use.M0\n");
    assert_eq!(names(&project.run().0), ["Use.M0", "Use.M1", "Use.M2"], "all of them compile from nothing");
    let ran = project.run_after(|project| project.write("Use.M0", "module\n-- two\n"));
    assert_eq!(names(&ran), ["Use.M0", "Use.M1"], "the one with the header, and not the plain one beside it");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
}

/// Compile-time code starts a program. No question stands for what the program does, so the module compiles in every build,
/// also where nothing changed. What imports it is kept.
///
/// Real: `test/surroundings.py`, case `rights-lost` (`Garden.Run`, "nothing changes"); the row of the program in the record is
/// that of a record of r27.2.
#[test]
fn a_module_that_starts_a_program_compiles_in_every_build() {
    let project = Project::new("programs", "-- one\n", 2);
    let say = project.0.join("root/say.sh");
    fs::write(&say, "#!/bin/sh\necho one\n").unwrap();
    fs::set_permissions(&say, fs::Permissions::from_mode(0o755)).unwrap();
    project.write("Use.M0", "import Fast\n-- starts ./say.sh\n");
    assert_eq!(names(&project.run().0), ["Fast", "Use.M0", "Use.M1"], "all of them compile from nothing");
    for _ in 0..2 {
        assert_eq!(names(&project.run().0), ["Use.M0"], "nothing changed, and it starts a program");
    }
}

/// Compile-time code lists a directory by a link. One more entry comes there: the module compiles again.
///
/// Real: `test/surroundings.py`, case `written-beside-by-a-link` (`Garden.List` lists `other`, a link to `shared`, and one more
/// entry is written there), and case `directory`; the row of the listing in the record is that of a record of r27.2.
#[test]
fn a_module_that_listed_a_directory_compiles_again_once_another_entry_is_there() {
    let project = Project::new("listings", "-- one\n", 2);
    let shared = project.0.join("root/shared");
    fs::create_dir(&shared).unwrap();
    fs::write(shared.join("kept"), "").unwrap();
    symlink("shared", project.0.join("root/other")).unwrap();
    project.write("Use.M0", "import Fast\n-- lists other\n");
    assert_eq!(names(&project.run().0), ["Fast", "Use.M0", "Use.M1"], "all of them compile from nothing");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    let ran = project.run_after(|_| fs::write(shared.join("two"), "two").unwrap());
    assert_eq!(names(&ran), ["Use.M0"], "the directory that it listed has one more entry");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
}

/// Compile-time code reads a file, and puts another file in its place by a rename, and does not say so. The first build does
/// it; the next one starts the module again, as a build from nothing does once too, and then it is kept. No build says that
/// somebody else changed what the module read.
///
/// Real: `test/surroundings.py`, case `read-and-renamed-itself`; the rows of the write and the rename in the record are those of
/// a record of r27.2.
#[test]
fn a_module_that_wrote_what_it_read_is_not_told_that_somebody_else_did() {
    let project = Project::new("own-doing", "-- one\n", 2);
    let note = project.0.join("root/note");
    fs::write(&note, "old").unwrap();
    project.write("Use.M0", "import Fast\n-- puts new in place of note\n");
    let told = |said: &str| -> Vec<String> {
        let lines =
            said.lines().filter(|line| line.contains(" changed while it ran") || line.contains(" changed after it"));
        lines.map(str::to_owned).collect()
    };
    let (ran, _, said) = project.run_said();
    assert_eq!(names(&ran), ["Fast", "Use.M0", "Use.M1"], "all of them compile from nothing: {said}");
    assert_eq!(fs::read_to_string(&note).unwrap(), "new", "it put its file there");
    assert_eq!(told(&said), [""; 0], "nobody else changed what it read: {said}");
    let (ran, _, said) = project.run_said();
    assert_eq!(names(&ran), ["Use.M0"], "it starts again, as in a build from nothing: {said}");
    assert_eq!(told(&said), [""; 0], "nobody else changed what it read: {said}");
    let (ran, _, said) = project.run_said();
    assert_eq!(ran, BTreeMap::new(), "nothing changed: {said}");
}

/// A flag of the C compiler for the native library (`moreLeancArgs`) or of its link (`moreLinkArgs`) becomes another one, which
/// makes other native code. The steps run again, and the build holds what a build from nothing with that flag makes.
///
/// Real: `test/midrun.py`, cases `leanc-args` (`-O1` for `-O3`) and `link-args` (`--hash-style=both` for `gnu`), and case 7 of
/// `test/run_native.py`.
#[test]
fn a_native_step_whose_flags_change_runs_again() {
    for (name, key, was, now, step) in [
        ("leanc", "leanc_args", "-O3", "-O1", "Fast:c.o"),
        ("link", "link_args", "-Wl,--hash-style=gnu", "-Wl,--hash-style=both", "Fast:shared"),
    ] {
        let at = format!("/libs/0/native/{key}");
        let project = Project::new(&format!("native-{name}"), "-- one\n", 2);
        set(&project, &at, json!([was]));
        let (modules, _) = ran(&project);
        assert_eq!(modules.len(), 3, "{name}: all of them compile from nothing");
        set(&project, &at, json!([now]));
        let (modules, units) = ran(&project);
        assert!(units.iter().any(|unit| unit == step), "{name}: {step} runs with the other flag: {units:?}");
        assert_eq!(modules, ["Use.M0", "Use.M1"], "{name}: what loads the library, which is another one now");
        let fresh = Project::new(&format!("native-{name}-fresh"), "-- one\n", 2);
        set(&fresh, &at, json!([now]));
        ran(&fresh);
        assert_eq!(others(&built(&project), &built(&fresh)), [""; 0], "{name}: as from nothing");
        assert_eq!(ran(&project), (vec![], vec![]), "{name}: nothing changed");
    }
}

/// The outputs of a module are links to files of a person's, and the module compiles. Its new files take the places of the
/// links, and no file of the person's changes.
///
/// Real: `test/links.py`, case `output-link`.
#[test]
fn a_module_whose_outputs_are_links_leaves_the_files_that_they_lead_to_as_they_were() {
    let project = Project::new("output-link", "-- one\n", 1);
    ran(&project);
    let person = project.0.join("person");
    fs::create_dir(&person).unwrap();
    let build = project.0.join("root/.lake/build");
    let outputs = ["lib/lean/Fast.olean", "lib/lean/Fast.ilean", "ir/Fast.c"];
    for (at, output) in outputs.iter().enumerate() {
        let (path, theirs) = (build.join(output), person.join(at.to_string()));
        assert!(path.is_file(), "{output} is there");
        fs::write(&theirs, format!("the person's file {at}")).unwrap();
        fs::remove_file(&path).unwrap();
        symlink(&theirs, &path).unwrap();
    }
    project.write_fast("-- two\n");
    let (is_good, ran_now, _, [_, said]) = project.try_with(&[]);
    for (at, output) in outputs.iter().enumerate() {
        let theirs = fs::read_to_string(person.join(at.to_string())).unwrap();
        assert_eq!(theirs, format!("the person's file {at}"), "the file to which {output} led");
    }
    assert!(is_good && ran_now.contains_key("Fast"), "it compiles: {said}");
    for output in outputs {
        let path = build.join(output);
        assert!(
            !path.is_symlink() && fs::read_to_string(&path).unwrap() == "-- two\n",
            "{output} is a file of its own"
        );
    }
    let fresh = Project::new("output-link-fresh", "-- two\n", 1);
    ran(&fresh);
    assert_eq!(others(&built(&project), &built(&fresh)), [""; 0], "as from nothing");
    assert_eq!(ran(&project), (vec![], vec![]), "nothing changed");
}

/// What a run says of the files that Lake loaded the project from, where one changed while it had them loaded.
const LOADED: &str = "changed while this run had it loaded; the next run loads it again";

/// A project with a lakefile, which Lake names as the file that it loaded the project from, with the manifest where `manifest`.
fn with_lakefile(name: &str, manifest: bool) -> (Project, PathBuf) {
    let project = Project::new(name, "-- one\n", 2);
    let root = project.0.join("root");
    fs::write(root.join("lakefile.toml"), "name = \"p\"\n").unwrap();
    let mut loaded = vec![root.join("lakefile.toml")];
    loaded.extend(manifest.then(|| root.join("lake-manifest.json")));
    let file = project.0.join("root/project.json");
    let mut json: Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
    json["loaded"] = json!(loaded);
    fs::write(file, json.to_string()).unwrap();
    (project, root.join("lakefile.toml"))
}

/// A module that compiles writes the lakefile while the run has it loaded: with another text, the run says so in one line, and
/// with the bytes that it had, it says nothing.
///
/// Real: `test/midrun.py`, cases `options` (the lakefile gets another `leanOptions`) and `lakefile-again` (it is written with the
/// bytes that it had).
#[test]
fn a_run_says_which_lakefile_changed_while_it_had_it_loaded() {
    for (name, text, is_said) in [("lakefile-other", "name = \"q\"", true), ("lakefile-again", "name = \"p\"", false)] {
        let (project, lakefile) = with_lakefile(name, false);
        let (ran, _, said) = project.run_said();
        assert_eq!(ran.len(), 3, "{name}: all of them compile from nothing");
        assert!(!said.contains(LOADED), "{name}: nothing changed: {said}");
        project.write("Use.M0", &format!("import Fast\n-- writes {} with {text}\n", lakefile.display()));
        let (ran, _, said) = project.run_said();
        assert_eq!(names(&ran), ["Use.M0"], "{name}");
        assert_eq!(fs::read_to_string(&lakefile).unwrap(), format!("{text}\n"), "{name}: the compile wrote it");
        let line = format!("leanplug: lakefile.toml {LOADED}");
        let lines: Vec<&str> = said.lines().filter(|said| said.contains(LOADED)).collect();
        assert_eq!(lines, if is_said { vec![line.as_str()] } else { vec![] }, "{name}: {said}");
    }
}

/// Lake writes the manifest of a project that has none while it loads it. That is no change of what the run loaded, in that run
/// or in the next one.
///
/// Real: `test/midrun.py`, case `manifest-made`.
#[test]
fn a_manifest_that_lake_made_while_it_loaded_the_project_is_no_change() {
    let (project, _) = with_lakefile("manifest-made", true);
    let manifest = project.0.join("root/lake-manifest.json");
    let loading = json!({"write": [[manifest, "{\"version\": \"1.1.0\", \"packages\": []}\n"]]}).to_string();
    let (is_good, ran, _, [_, said]) = project.try_with(&[("LOADING", &*loading)]);
    assert!(is_good && ran.len() == 3, "all of them compile from nothing: {said}");
    assert!(manifest.exists(), "the load wrote it");
    assert!(!said.contains(LOADED), "the first run: {said}");
    let (ran, _, said) = project.run_said();
    assert!(ran.is_empty() && !said.contains(LOADED), "the next run: {said}");
}
