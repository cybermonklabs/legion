"""hooks.py DIR [--observer-only]: puts the scratch price marks into the sources below DIR (tools/incremental). Each place has to be
there once. Never for keeps."""
import pathlib, shutil, sys

root = pathlib.Path(sys.argv[1])
only_observer = "--observer-only" in sys.argv
only_lean = "--lean-only" in sys.argv
HERE = pathlib.Path(__file__).resolve().parent

def put(rel, old, new):
    if only_lean and not rel.startswith("lean/") or only_observer and not rel.startswith("observer/"):
        return
    p = root / rel
    t = p.read_text()
    assert t.count(old) == 1, f"{rel}: not there once: {old[:80]!r} ({t.count(old)})"
    p.write_text(t.replace(old, new))

P = "crate::price"
if not only_lean:
    shutil.copy(HERE / "price.rs", root / "observer/src/price.rs")
    lib = (root / "observer/src/lib.rs").read_text()
    first = lib.index("\nmod ") if "\nmod " in lib else lib.index("\npub mod ")
    (root / "observer/src/lib.rs").write_text(lib[:first] + "\npub mod price;" + lib[first:])
put("observer/src/lib.rs", """        self.kill();
        if self.way != Way::None {
            let _ = self.save();
        }
""", f"""        let k0 = {P}::thread_ns();
        self.kill();
        {P}::add({P}::KILL_CPU, {P}::thread_ns() - k0);
        if self.way != Way::None {{
            let s0 = {P}::thread_ns();
            let _ = self.save();
            {P}::add({P}::SAVE_CPU, {P}::thread_ns() - s0);
        }}
""")
put("observer/src/notify.rs", """                self.answer(&call);
""", f"""                let (c0, w0) = ({P}::thread_ns(), {P}::wall_ns());
                {P}::IN_STOP.set(true);
                self.answer(&call);
                {P}::IN_STOP.set(false);
                {P}::add({P}::STOPS, 1);
                {P}::add({P}::STOP_CPU, {P}::thread_ns() - c0);
                {P}::add({P}::STOP_WALL, {P}::wall_ns() - w0);
""")
put("observer/src/notify.rs", """        let ended = child::wait(pid);
""", f"""        let ended = child::wait(pid);
        {P}::ENDED[0].store({P}::thread_ns(), std::sync::atomic::Ordering::Relaxed);
        {P}::ENDED[1].store({P}::wall_ns(), std::sync::atomic::Ordering::Relaxed);
""")
put("observer/src/answer.rs", """fn digest_of(mut file: std::fs::File) -> Result<String, i32> {
""", f"""fn digest_of(file: std::fs::File) -> Result<String, i32> {{
    let c0 = {P}::thread_ns();
    let size = file.metadata().map(|m| m.len()).unwrap_or(0);
    let got = digest_of_timed(file);
    let cpu = {P}::thread_ns() - c0;
    {P}::add({P}::HASHES, 1);
    {P}::add({P}::HASH_BYTES, size);
    {P}::add({P}::HASH_CPU, cpu);
    if {P}::IN_STOP.get() {{
        {P}::add({P}::HASH_CPU_IN_STOPS, cpu);
    }}
    got
}}

fn digest_of_timed(mut file: std::fs::File) -> Result<String, i32> {{
""")
put("observer/src/mem.rs", """fn tree() -> HashMap<i32, (i32, u64)> {
""", f"""fn tree() -> HashMap<i32, (i32, u64)> {{
    let c0 = {P}::thread_ns();
    let all = tree_timed();
    let cpu = {P}::thread_ns() - c0;
    {P}::add({P}::SCANS, 1);
    {P}::add({P}::SCAN_CPU, cpu);
    if {P}::IN_STOP.get() {{
        {P}::add({P}::SCAN_CPU_IN_STOPS, cpu);
    }}
    all
}}

fn tree_timed() -> HashMap<i32, (i32, u64)> {{
""")


E = "crate::price"
put("engine/src/lib.rs", "\nuse std::fmt;\n", "\n/// Scratch.\n#[cfg(all(target_os = \"linux\", target_arch = \"x86_64\"))]\npub use observer::price;\n\nuse std::fmt;\n")
put("engine/src/start.rs", """            let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
            let handed = handover(&self.0, command, root)?;
""", f"""            let (p0, w0, s0, n0) = ({E}::process_ns(), {E}::wall_ns(), {E}::get({E}::STOP_CPU), {E}::get({E}::STOPS));
            let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
            let handed = handover(&self.0, command, root)?;
""")
put("engine/src/start.rs", """            Ok(Box::new(Watched { process, born }))
""", f"""            {E}::add({E}::START_CPU, ({E}::process_ns() - p0).saturating_sub({E}::get({E}::STOP_CPU) - s0));
            {E}::add({E}::START_WALL, {E}::wall_ns() - w0);
            {E}::add({E}::STOPS_DURING_START, {E}::get({E}::STOPS) - n0);
            Ok(Box::new(Watched {{ process, born }}))
""")
put("engine/src/start.rs", """            let code = self.process.wait().on("its end")?;
""", f"""            let code = self.process.wait().on("its end")?;
            let at = |i: usize| {E}::ENDED[i].load(std::sync::atomic::Ordering::Relaxed);
            {E}::add({E}::END_CPU, {E}::thread_ns().saturating_sub(at(0)));
            {E}::add({E}::END_WALL, {E}::wall_ns().saturating_sub(at(1)));
""")
put("engine/src/world.rs", """    let mut hash = Sha256::new();
    let mut part = PART.take();
""", f"""    let h0 = {E}::thread_ns();
    let mut hash = Sha256::new();
    let mut part = PART.take();
""")
put("engine/src/world.rs", """            PART.set(part);
            return Ok(hex(hash));
        }
        profile::bytes(Class::Hash, size);
""", f"""            PART.set(part);
            {E}::add({E}::ENGINE_HASHES, 1);
            {E}::add({E}::ENGINE_HASH_CPU, {E}::thread_ns() - h0);
            return Ok(hex(hash));
        }}
        {E}::add({E}::ENGINE_HASH_BYTES, size as u64);
        profile::bytes(Class::Hash, size);
""")


L = "incremental::price"
put("lean/src/native.rs", """    match recorder(watch).and_then(|mut starter| starter.start(&command, &project.root)) {
""", """    let off = std::env::var_os("LAKESIDE_PRICE_PLAIN").is_some();
    let started = if off {
        drop(watch);
        Err(Error::new("off for the measurement"))
    } else {
        recorder(watch).and_then(|mut starter| starter.start(&command, &project.root))
    };
    match started {
""")
put("lean/src/plug.rs", """    fn make(&self, step: usize) -> Vec<Event> {
""", f"""    fn make(&self, step: usize) -> Vec<Event> {{
        let children = || {{
            let mut usage: libc::rusage = unsafe {{ std::mem::zeroed() }};
            unsafe {{ libc::getrusage(libc::RUSAGE_CHILDREN, &raw mut usage) }};
            let ns = |time: libc::timeval| time.tv_sec.unsigned_abs() * 1_000_000_000 + time.tv_usec.unsigned_abs() * 1000;
            ns(usage.ru_utime) + ns(usage.ru_stime)
        }};
        let _ = {L}::take();
        let (p0, c0, w0) = ({L}::process_ns(), children(), {L}::wall_ns());
        let events = self.make_timed(step);
        let (p1, c1, w1) = ({L}::process_ns(), children(), {L}::wall_ns());
        let plain = std::env::var_os("LAKESIDE_PRICE_PLAIN").is_some();
        eprintln!(
            "PRICE {{{{\\"unit\\": \\"{{}}\\", \\"plain\\": {{plain}}, \\"self_cpu_ns\\": {{}}, \\"children_cpu_ns\\": {{}}, \\"wall_ns\\": {{}}, {{}}}}}}",
            self.steps[step].name,
            p1 - p0,
            c1 - c0,
            w1 - w0,
            {L}::take()
        );
        events
    }}

    fn make_timed(&self, step: usize) -> Vec<Event> {{
""")
put("lean/src/plug.rs", """            let end = incremental::plugin::watched(&mut record, &self.project.root, &places, &mut events, ran);
""", f"""            let (r0, rw0) = ({L}::thread_ns(), {L}::wall_ns());
            let end = incremental::plugin::watched(&mut record, &self.project.root, &places, &mut events, ran);
            {L}::add({L}::READ_CPU, {L}::thread_ns() - r0);
            {L}::add({L}::READ_WALL, {L}::wall_ns() - rw0);
""")
print("hooks in", root)
