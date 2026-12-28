import os
import subprocess
import tempfile
from pathlib import Path


ROOT = Path(os.environ["REWRITE_REPO_ROOT"]).resolve()
SAVED = Path(__file__).resolve().parent
HEAD = "0272ccf4c4b8927ad03886c23fbd20cb5981e10e"
PLAIN = "packages/dispatch/e2e/ask-card-rewrite-plain.e2e.ts"
INSTRUCTIONS = "packages/dispatch/e2e/ask-card-rewrite-instructions.e2e.ts"


def replace_once(text, old, new):
    assert text.count(old) == 1, old
    return text.replace(old, new)


def add_first_words_measurement(text):
    text = replace_once(text, 'const VIEWPORT =', 'const FIRST_NEW_PHRASE = "Before any ledger row moves";\n\nconst VIEWPORT =')
    text = replace_once(text, '  readonly asked: string;', '  readonly asked: string;\n  readonly phraseVisible?: boolean;')
    text = replace_once(text, '    __plainSamples?: Sample[];', '    __plainSamples?: Sample[];\n    __plainPressAt?: number;')
    text = replace_once(text, '    ({ cardSelector }) => {', '    ({ cardSelector, phrase }) => {')
    text = replace_once(text, '      window.__plainSamples = samples;', '''      window.__plainSamples = samples;
      window.addEventListener("keydown", (event) => {
        if (event.key === "r") window.__plainPressAt = performance.now();
      }, true);
      const phraseInView = (question: Element | undefined | null, viewport: Element | null) => {
        if (!question || !question.textContent?.includes(phrase)) return false;
        if (!question.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
          return false;
        }
        const box = question.getBoundingClientRect();
        const pane = viewport?.getBoundingClientRect();
        const clip = {
          top: Math.max(0, box.top, pane?.top ?? 0),
          bottom: Math.min(window.innerHeight, box.bottom, pane?.bottom ?? window.innerHeight),
          left: Math.max(0, box.left, pane?.left ?? 0),
          right: Math.min(window.innerWidth, box.right, pane?.right ?? window.innerWidth),
        };
        const nodes = document.createTreeWalker(question, NodeFilter.SHOW_TEXT);
        for (let node = nodes.nextNode(); node !== null; node = nodes.nextNode()) {
          const offset = node.textContent?.indexOf(phrase) ?? -1;
          if (offset < 0) continue;
          const range = document.createRange();
          range.setStart(node, offset);
          range.setEnd(node, offset + phrase.length);
          const rects = Array.from(range.getClientRects());
          return rects.length > 0 && rects.every((rect) =>
            rect.top >= clip.top && rect.bottom <= clip.bottom &&
            rect.left >= clip.left && rect.right <= clip.right
          );
        }
        return false;
      };''')
    text = replace_once(text, '          pane: paneTop,', '''          pane: paneTop,
          phraseVisible: phraseInView(
            question,
            question?.closest('[data-testid="inbox-pane-scroller"]') ?? null
          ),''')
    text = replace_once(text, '    { cardSelector: opened.cardSelector }', '    { cardSelector: opened.cardSelector, phrase: FIRST_NEW_PHRASE }')
    return replace_once(text, '      expectStationary(samples, applied);', '''      expectStationary(samples, applied);
      const pressedAt = await page.evaluate(() => window.__plainPressAt);
      if (pressedAt === undefined) throw new Error("The sampler missed the Rewrite keypress");
      await test.info().attach("plain-rewrite-frames", {
        body: JSON.stringify({ pressedAt, samples }),
        contentType: "application/json",
      });
      const maxGap = Math.max(...samples.slice(1).map(
        (sample, index) => sample.t - samples[index]!.t
      ));
      expect(maxGap, "the raw animation clock missed no interval over 50 ms").toBeLessThanOrEqual(50);
      const newPhrase = samples.findIndex((sample) => sample.phraseVisible);
      expect(samples[0]?.asked).not.toContain(FIRST_NEW_PHRASE);
      expect(newPhrase, "a distinct phrase was visible in the streamed draft").toBeGreaterThan(0);
      expect(newPhrase).toBeLessThan(applied);
      expect((samples[newPhrase]?.t ?? 0) - pressedAt).toBeGreaterThan(0);
      const move = largestMove(samples, newPhrase, newPhrase, ["options", "answer", "question"]);
      expect(Math.abs(move.px), "first visible new phrase frame").toBeLessThanOrEqual(STILL_PX);''')


def open_approval_drawer_row(text):
    text = replace_once(text, 'import { safariPress } from "./safari-press";', 'import { safariPress } from "./safari-press";\nimport { settledState } from "./settled";')
    return replace_once(text, '    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-ask-card="${id}"]`);', '''    const row = drawer(page).locator(`[data-inbox-row="${id}"]`);
    const shortHead = row.locator(":scope > div > [data-inbox-row-head]");
    const card = row.locator(`[data-ask-card="${id}"]`);
    const state = await settledState(`approval row ${id}`, [
      ["short", shortHead],
      ["open", card],
    ]);
    if (state === "short") await shortHead.locator("time").click();''')


def run():
    assert subprocess.check_output(["git", "rev-parse", "--show-toplevel"], cwd=ROOT).decode().strip() == str(ROOT)
    with tempfile.TemporaryDirectory(prefix="rewrite-plain-visible-") as directory:
        env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / "index"))

        def git(*args, **kwargs):
            return subprocess.check_output(["git", *args], cwd=ROOT, env=env, **kwargs)

        git("read-tree", HEAD)
        for path, change in ((PLAIN, add_first_words_measurement), (INSTRUCTIONS, open_approval_drawer_row)):
            after = change(git("show", f"{HEAD}:{path}").decode()).encode()
            blob = git("hash-object", "-w", "--stdin", input=after).decode().strip()
            git("update-index", "--cacheinfo", "100644", blob, path)
        git("diff", "--cached", "--check", HEAD)
        assert set(git("diff", "--cached", "--name-only", HEAD).decode().splitlines()) == {PLAIN, INSTRUCTIONS}
        tree = git("write-tree").decode().strip()
        with (SAVED / "rewrite-d57-plain-visible.patch").open("xb") as out:
            out.write(git("diff", "--cached", "--no-ext-diff", "--no-color", "--binary", "--full-index", HEAD))
        print(tree)


if __name__ == "__main__":
    run()
