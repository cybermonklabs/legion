function* pairsIn(directory: string, withBase: boolean): Generator<Pair> {
  const head = bothOf(join(directory, "head"));
  const base = withBase ? serverOf(join(directory, "base")) : undefined;
  const read = join(directory, "base-read");
  const again = existsSync(read) ? records<Text>(join(read, "corpus.jsonl")) : undefined;
  const baseRead = again && bothOf(read);
  let next = again?.next().value;
  for (const text of records<Text>(join(directory, "corpus.jsonl"))) {
    const server = base?.(text);
    if (!baseRead || next?.id !== text.id) {
      yield { head: head(text), base: server };
      continue;
    }
    yield { head: head(text), base: baseRead(text) };
    next = again.next().value;
  }
}

function writeFaults(directory: string): void {
  const head = bothOf(join(directory, "head"));
  for (const text of records<Text>(join(directory, "corpus.jsonl"))) {
    if (judge(head(text)).length > 0) console.log(JSON.stringify(text));
  }
}
