"""Extends the tester's random test for draft 16: many askers in one request, and `made`. Run once in a fresh copy."""
import pathlib


def edit(name, pairs):
    p = pathlib.Path(__file__).parent / "src" / name
    s = p.read_text()
    for a, b in pairs:
        assert s.count(a) == 1, (name, s.count(a), a)
        s = s.replace(a, b)
    p.write_text(s)


edit("plug.rs", [
    ("    takes: usize,\n    seed: u64,\n}", "    takes: usize,\n    askers: bool,\n    made: bool,\n    seed: u64,\n}"),
    ("        takes: if r.odds(40) { 1 } else { 1 + r.below(8) },\n        seed,\n",
     "        takes: if r.odds(40) { 1 } else { 1 + r.below(8) },\n        askers: r.odds(50),\n        made: r.odds(60),\n        seed,\n"),
    ('        "numbers": style.numbers}}));', '        "numbers": style.numbers, "askers": style.askers}}));'),
    # An output is changed by the end of a unit and by nothing else, as the README asks of `made`.
    ('''                own.rests = vec![json!({"output": [w[1], "full"]})];
                if let Some(l)''', '''                own.rests = vec![if self.style.made { json!({"made": null}) } else { json!({"output": [w[1], "full"]}) }];
                if let Some(l)'''),
    ('''            "deep" => {
''', '''            // What an asker sees of an output depends on its order. For all it is the whole output.
            "osees" => {
                let made = if self.style.made { json!({"made": null}) } else { json!({"output": [w[0], "full"]}) };
                let all = text(&self.at(&format!("out/{}/full", w[1])));
                own.rests = vec![made];
                match asker {
                    None => {
                        own.by_asker = true;
                        own.answer = json!(sha(all.as_bytes()));
                    }
                    Some(a) => {
                        own.rests.push(self::own("view", a));
                        let at = self.lines(&format!("askers/{a}")).len() % 3;
                        own.answer = all.lines().nth(at).map_or(json!(false), |l| json!(format!("{l} {at}")));
                    }
                }
            }
            "deep" => {
'''),
    ('''            "run" => {
                let id = of["id"].as_u64().unwrap();''', '''            "answer_many" => {
                let open = plug.out.lock().unwrap().open.len();
                if open >= style.takes || !style.askers {
                    plug.bad(format!("an `answer_many` while {open} requests are open, of {}, askers {}", style.takes, style.askers));
                }
                let mut answers: Vec<Value> = vec![];
                for one in of.as_array().unwrap() {
                    let (asker, none) = (one["asker"].as_str(), HashMap::new());
                    answers.extend(one["questions"].as_array().unwrap().iter().map(|q| plug.answer(&full(q), asker, &none)));
                }
                plug.say(&json!({"answers": answers}));
            }
            "run" => {
                let id = of["id"].as_u64().unwrap();'''),
])
edit("prop.rs", [
    ("                    ops.push(self.read_of(r, n));\n", "                    ops.push(self.read_of(r, n, asker.as_deref()));\n"),
    ("    fn read_of(&self, r: &mut Rng, n: &Value) -> Value {\n        let (u, id) = (n[\"unit\"].clone(), n[\"id\"].clone());\n",
     "    fn read_of(&self, r: &mut Rng, n: &Value, asker: Option<&str>) -> Value {\n"
     "        let (u, id) = (n[\"unit\"].clone(), n[\"id\"].clone());\n"
     "        if asker.is_some() && r.odds(50) {\n"
     "            return json!([\"own\", \"osees\", json!([u, id]).to_string()]);\n        }\n"),
    ("                        let read = self.read_of(r, n);\n", "                        let read = self.read_of(r, n, d[\"asker\"].as_str());\n"),
    ('!ops[i].to_string().contains("outline")', '!ops[i].to_string().contains("outline") && !ops[i].to_string().contains("osees")'),
    # A check that could not do its work was counted and not named.
    ('if c != 0 && !x.contains("nothing was checked") && real > 0 {', 'if c != 0 && !x.contains("nothing was checked") {'),  # and by hand: KNOWN_MADE
])
