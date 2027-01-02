function sessionsDatabase(){ if (!process.env.TEST_DSN) throw new Error('no process names the database of the conversations'); return process.env.TEST_DSN; }
async function readStored(sessions: string[]) {
  let sql: InstanceType<typeof Bun.SQL> | undefined;
  const named = (text: string) => {
    for (const line of text.split("\n", 2))
      try {
        const { type, id } = JSON.parse(line);
        if (type === "session") return String(id).toLowerCase();
        if (type !== "title") return;
      } catch {
        return;
      }
  };
  try {
    const database = new Bun.SQL(sessionsDatabase(), { max: 1 });
    sql = database;
    const textOf = async (session: string, files: { path: string }[]) => {
      for (const { path } of files) {
        const [row] = await database`select f.content || coalesce((
            select string_agg(p.content, '' order by p.start_offset)
            from public.omp_session_files_parts p where p.path = f.path), '') as text
          from public.omp_session_files f where f.path = ${path}`;
        if (row && named(row.text) === session) return row.text;
      }
    };
    const texts = [];
    for (const session of sessions.map((each) => each.toLowerCase())) {
      const name = `_${session}.jsonl`;
      const text =
        (await textOf(
          session,
          await sql`select path from public.omp_session_files_ids i
            join public.omp_session_files f using (path)
            where i.session_id = ${session} order by f.mtime_ms desc, path`
        )) ??
        (await textOf(
          session,
          await sql`select path from public.omp_session_files
            where right(path, ${name.length}) = ${name} order by mtime_ms desc, path`
        ));
      if (text) texts.push(text);
    }
    console.log(JSON.stringify(texts));
  } catch (error) {
    const { code, message } = error as { code?: unknown; message: string };
    const why = message.startsWith("no process names") ? message : code;
    throw new Error(`the database of the conversations gives no answer: ${why}`);
  } finally {
    await sql?.close();
  }
}

await readStored(JSON.parse(process.argv[2]));
