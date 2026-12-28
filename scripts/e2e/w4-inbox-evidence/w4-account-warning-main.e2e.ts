/** @stack real The two signed-in readers and current ask assignment come from the Dispatch server. */
import { createAsk, createIssue, createProject, devSignInPath, getAsk, patchIssue } from "./api";
import { asSession } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const [first, second] of [["alice", "bob"], ["bob", "alice"]] as const) {
  test(`a different reader receives the draft warning, ${first} to ${second} and back`, async ({ browser }) => {
    await createProject({ key: "CORE", name: "Draft warning check" });
    const issue = await createIssue({ project: "CORE", title: "Draft ownership" });
    await patchIssue(issue.key, { assignee: first });
    const ask = await createAsk(issue.key, { question: "Which window should we use?" }, asSession());
    const context = await asUser(browser, first);
    try {
      const page = await context.newPage();
      page.on("dialog", (dialog) => void dialog.accept());
      const signInTab = await context.newPage();
      const answer = page.getByTestId("main-content").getByTestId(`ask-${ask.id}`).getByRole("textbox", { name: "Your answer" });
      const warning = page.getByText(/draft.*could not be saved.*until.*reload or switch/i);
      const answerWrites: string[] = [];
      page.on("request", (request) => {
        if (request.method() === "POST" && new URL(request.url()).pathname === `/api/v1/asks/${ask.id}/answer`) {
          answerWrites.push(request.method());
        }
      });
      const signIn = async (login: string) => {
        await signInTab.goto(devSignInPath(login));
        await expect.poll(() => signInTab.evaluate(async () => (await (await fetch("/auth/whoami")).json()).login)).toBe(login);
        await patchIssue(issue.key, { assignee: login });
        await expect.poll(async () => (await getAsk(ask.id)).ask.waiting_on_person).toBe(login);
        await page.reload();
      };

      await page.goto(`/issues/${issue.key}/conversation`);
      await answer.fill(`${first}'s original draft`);
      await expect(warning).toHaveCount(0);
      await page.reload();
      await expect(answer).toHaveValue(`${first}'s original draft`);

      await signIn(second);
      await expect(answer).toHaveValue("");
      await expect(warning).toHaveCount(0);
      await answer.fill(`${second}'s temporary draft`);
      await expect(warning).toBeVisible();
      await expect(answer).toHaveValue(`${second}'s temporary draft`);
      await test.info().attach("account-switch-warning", { body: await page.screenshot(), contentType: "image/png" });

      await signIn(first);
      await expect(answer).toHaveValue(`${first}'s original draft`);
      await expect(warning).toHaveCount(0);
      expect(answerWrites).toEqual([]);
      expect((await getAsk(ask.id)).ask.state).toBe("open");
    } finally {
      await context.close();
    }
  });
}
