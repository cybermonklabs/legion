import { afterEach, expect, test } from "bun:test";
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import { useState } from "react";
import {
  Combobox,
  ComboboxClear,
  ComboboxInput,
  Menu,
  MenuCheckboxItem,
  MenuItem,
  MenuPopup,
  MenuTrigger,
  Tab,
  TabList,
  TabPanel,
  Tabs,
} from "./index";
import { type RestoreFocus, usePopupFinalFocus } from "./layers";

test("by default a tab list moves the focus with an arrow key and selects a tab only when it is pressed", async () => {
  render(
    <Tabs defaultValue="overview">
      <TabList aria-label="Sections">
        <Tab value="overview">Overview</Tab>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  const overview = screen.getByRole("tab", { name: "Overview" });
  const notes = screen.getByRole("tab", { name: "Notes" });
  act(() => overview.focus());
  await act(async () => {
    fireEvent.keyDown(overview, { key: "ArrowRight" });
  });
  expect(document.activeElement).toBe(notes);
  expect(overview.getAttribute("aria-selected")).toBe("true");
  expect(notes.getAttribute("aria-selected")).toBe("false");
  fireEvent.click(notes);
  expect(notes.getAttribute("aria-selected")).toBe("true");
});

test("the button that empties a combobox is a Tab stop unless the page says otherwise", () => {
  render(
    <>
      <Combobox defaultValue="Ada" items={["Ada"]}>
        <ComboboxInput aria-label="Owner" />
        <ComboboxClear>Clear</ComboboxClear>
      </Combobox>
      <Combobox defaultValue="Ada" items={["Ada"]}>
        <ComboboxInput aria-label="Reviewer" />
        <ComboboxClear tabIndex={-1}>Clear</ComboboxClear>
      </Combobox>
    </>
  );
  const clears = screen.getAllByRole("button", { name: "Clear" });
  expect(clears.map((clear) => clear.tabIndex)).toEqual([0, -1]);
});

function HeldMenu() {
  const [held, setHeld] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setHeld(false)}>
        Enable actions
      </button>
      <Menu held={held}>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup aria-label="Actions">
          <MenuItem>Assign</MenuItem>
        </MenuPopup>
      </Menu>
    </>
  );
}

test("a held menu keeps its trigger and refuses to open until released", async () => {
  render(<HeldMenu />);
  const trigger = screen.getByRole("button", { name: "Actions" });
  expect(trigger.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(trigger);
  expect(trigger.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByRole("menu")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Enable actions" }));
  expect(trigger.getAttribute("aria-disabled")).not.toBe("true");
  fireEvent.click(trigger);
  expect(await screen.findByRole("menuitem", { name: "Assign" })).toBeDefined();
});

function PinMenu({ onPress }: { onPress: () => void }) {
  return (
    <>
      <Menu open>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup aria-label="Actions">
          <MenuItem closeOnClick={false} onClick={onPress}>
            Pin
          </MenuItem>
          <MenuCheckboxItem onClick={onPress}>Watch</MenuCheckboxItem>
        </MenuPopup>
      </Menu>
      <input aria-label="Title" />
      <button type="button">Page target</button>
    </>
  );
}

const actionsTrigger = () => screen.getByRole("button", { name: "Actions", hidden: true });

function reaches(control: HTMLElement, init: KeyboardEventInit & { keyCode?: number }) {
  let arrived = false;
  const note = () => {
    arrived = true;
  };
  control.addEventListener("keydown", note);
  fireEvent.keyDown(control, init);
  control.removeEventListener("keydown", note);
  return arrived;
}

for (const [key, name] of [
  [" ", "Space"],
  ["Enter", "Enter"],
] as const) {
  const repeat = { key, repeat: true };

  for (const [role, item] of [
    ["menuitem", "Pin"],
    ["menuitemcheckbox", "Watch"],
  ] as const) {
    test(`a ${role} takes ${name} once however long it is held, and none of it reaches the menu's own trigger until the key is released`, () => {
      let presses = 0;
      render(<PinMenu onPress={() => presses++} />);
      const own = screen.getByRole(role, { name: item });
      const trigger = actionsTrigger();
      fireEvent.keyDown(own, repeat);
      expect(presses, "a key held since before the menu opened").toBe(0);
      fireEvent.keyDown(own, { key });
      fireEvent.keyDown(own, repeat);
      expect(presses).toBe(1);
      expect(reaches(trigger, repeat), "the same hold").toBe(false);
      fireEvent.keyDown(trigger, { key: "Shift" });
      expect(reaches(trigger, repeat), "the same hold with Shift down").toBe(false);
      fireEvent.keyUp(trigger, { key: "Shift" });
      expect(reaches(trigger, repeat), "the same hold with Shift up again").toBe(false);
      fireEvent.keyUp(trigger, { key });
      fireEvent.keyDown(own, { key });
      expect(presses, "a new press").toBe(2);
      fireEvent.keyUp(own, { key });
      expect(reaches(trigger, repeat), "after the release").toBe(true);
    });
  }

  test(`${name} held since a press on a menu item reaches every control but the menu's own trigger`, () => {
    render(<PinMenu onPress={() => undefined} />);
    fireEvent.keyDown(screen.getByRole("menuitem", { name: "Pin" }), { key });
    const title = screen.getByLabelText("Title");
    expect(reaches(title, repeat)).toBe(true);
    expect(fireEvent.keyDown(title, repeat), "the box may type it").toBe(true);
    expect(reaches(screen.getByRole("button", { name: "Page target", hidden: true }), repeat)).toBe(
      true
    );
    expect(reaches(actionsTrigger(), repeat)).toBe(false);
  });

  test(`${name} pressed anew ends a hold whose release was never seen`, () => {
    render(<PinMenu onPress={() => undefined} />);
    fireEvent.keyDown(screen.getByRole("menuitem", { name: "Pin" }), { key });
    expect(reaches(actionsTrigger(), { key }), "the new press").toBe(true);
    expect(reaches(actionsTrigger(), repeat), "its hold").toBe(true);
  });

  test(`a window that loses the focus ends the hold of ${name}`, () => {
    render(<PinMenu onPress={() => undefined} />);
    const own = screen.getByRole("menuitem", { name: "Pin" });
    fireEvent.keyDown(own, { key });
    fireEvent.blur(own);
    expect(reaches(actionsTrigger(), repeat), "after a control's blur").toBe(false);
    fireEvent.blur(window);
    expect(reaches(actionsTrigger(), repeat), "after the window's").toBe(true);
  });

  for (const [mark, marked] of [
    ["isComposing", { isComposing: true }],
    ["key code 229", { keyCode: 229 }],
  ] as const) {
    test(`${name} of an input method, marked by ${mark}, starts no hold and is never taken`, () => {
      render(<PinMenu onPress={() => undefined} />);
      const own = screen.getByRole("menuitem", { name: "Pin" });
      fireEvent.keyDown(own, { ...marked, key });
      expect(reaches(actionsTrigger(), repeat), "after an input method's key").toBe(true);
      fireEvent.keyDown(own, { key });
      expect(reaches(actionsTrigger(), { ...marked, ...repeat }), "its repeat").toBe(true);
      expect(reaches(actionsTrigger(), repeat), "the hold goes on").toBe(false);
    });
  }

  test(`${name} held since a press on a menu item reaches the box that a menu with its own trigger is anchored to`, () => {
    const field = { current: null as HTMLDivElement | null };
    render(
      <>
        <div ref={field}>
          <input aria-label="Title" />
        </div>
        <Menu open>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup anchor={field} aria-label="Actions">
            <MenuItem>Pin</MenuItem>
          </MenuPopup>
        </Menu>
      </>
    );
    fireEvent.keyDown(screen.getByRole("menuitem", { name: "Pin" }), { key });
    expect(reaches(screen.getByLabelText("Title"), repeat)).toBe(true);
    expect(reaches(actionsTrigger(), repeat)).toBe(false);
  });

  test(`a menu without a trigger keeps ${name}, held since a press on its item, from the control it is anchored to`, () => {
    const anchor = { current: null as HTMLButtonElement | null };
    render(
      <>
        <button ref={anchor} type="button">
          More
        </button>
        <Menu open>
          <MenuPopup anchor={anchor} aria-label="More">
            <MenuItem>Pin</MenuItem>
          </MenuPopup>
        </Menu>
      </>
    );
    fireEvent.keyDown(screen.getByRole("menuitem", { name: "Pin" }), { key });
    expect(reaches(screen.getByRole("button", { name: "More", hidden: true }), repeat)).toBe(false);
  });
}

test("a tab controls the panel id its caller supplies", () => {
  render(
    <Tabs defaultValue="notes">
      <TabList aria-label="Project sections">
        <Tab value="notes">Notes</Tab>
      </TabList>
      <TabPanel value="notes" id="project-notes">
        Notes for the next review
      </TabPanel>
    </Tabs>
  );
  const tab = screen.getByRole("tab", { name: "Notes" });
  const panel = screen.getByRole("tabpanel", { name: "Notes" });
  expect(panel.id).toBe("project-notes");
  expect(tab.getAttribute("aria-controls")).toBe(panel.id);
  expect(panel.getAttribute("aria-labelledby")).toBe(tab.id);
});

test("a tab list draws the line below its tabs unless its caller draws one", () => {
  render(
    <Tabs defaultValue="notes">
      <TabList aria-label="Lined">
        <Tab value="notes">Notes</Tab>
      </TabList>
      <TabList aria-label="Unlined" lineBelow={false}>
        <Tab value="notes">Notes</Tab>
      </TabList>
    </Tabs>
  );
  expect(screen.getByRole("tablist", { name: "Lined" }).classList.contains("border-b")).toBe(true);
  expect(screen.getByRole("tablist", { name: "Unlined" }).classList.contains("border-b")).toBe(
    false
  );
});

const staged: HTMLElement[] = [];

function stage(...children: HTMLElement[]) {
  const holder = document.createElement("div");
  holder.append(...children);
  document.body.append(holder);
  staged.push(holder);
  return holder;
}

function panel(...children: HTMLElement[]) {
  const section = document.createElement("section");
  section.setAttribute("data-anchored-panel", "");
  section.append(...children);
  return section;
}

function button(name: string) {
  const element = document.createElement("button");
  element.textContent = name;
  return element;
}

function scene() {
  const invoker = button("Actions");
  const successor = document.createElement("div");
  successor.setAttribute("data-dialog-return", "");
  successor.tabIndex = -1;
  successor.append(invoker);
  const outside = document.createElement("input");
  const inside = button("Assign");
  const popup = panel(inside);
  popup.setAttribute("data-closed", "");
  const target = button("Caller's target");
  const besideInvoker = document.createElement("input");
  const parent = panel(besideInvoker);
  const elsewhere = document.createElement("input");
  stage(successor, outside, popup, target, parent, panel(elsewhere));
  return { invoker, successor, outside, inside, popup, target, parent, besideInvoker, elsewhere };
}

function opened(
  { invoker, popup }: { invoker: HTMLElement; popup: HTMLElement },
  restoreFocusTo?: RestoreFocus
) {
  const view = renderHook(({ open }) => usePopupFinalFocus(open, restoreFocusTo), {
    initialProps: { open: false },
  });
  act(() => invoker.focus());
  view.rerender({ open: true });
  popup.removeAttribute("data-closed");
  return view;
}

afterEach(() => {
  for (const holder of staged.splice(0)) holder.remove();
});

test("final focus inside the popup asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus lost to the page's body asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  act(() => opening.inside.blur());
  expect(view.result.current()).toBe(true);
});

test("final focus still on the opener, as in a combobox's input, takes the caller's target", () => {
  const opening = scene();
  const view = opened(opening, () => opening.target);
  expect(view.result.current()).toBe(opening.target);
});

test("final focus back on the control that had it at opening, without a caller's target, stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.inside.focus());
  act(() => opening.invoker.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus that a press or an action put on a control outside every popup stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.outside.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus on a control in the panel that holds the trigger stays there", () => {
  const opening = scene();
  const trigger = document.createElement("button");
  opening.parent.append(trigger);
  const view = opened({ invoker: trigger, popup: opening.popup });
  act(() => opening.besideInvoker.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus in another popup that was open before this one stays there", () => {
  const opening = scene();
  const view = opened(opening);
  act(() => opening.elsewhere.focus());
  expect(view.result.current()).toBe(false);
});

test("final focus in a popup opened from this one asks Base UI for its default return", () => {
  const opening = scene();
  const view = opened(opening);
  const nested = button("Snooze until Monday");
  stage(panel(nested));
  act(() => nested.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus in a panel that this popup kept mounted while closed asks Base UI for its default return", () => {
  const opening = scene();
  const list = button("Ari");
  opening.popup.append(panel(list));
  const view = opened(opening);
  act(() => list.focus());
  expect(view.result.current()).toBe(true);
});

test("final focus the reader moved outside wins over the caller's target and the successor", () => {
  const opening = scene();
  const view = opened(opening, () => opening.target);
  act(() => opening.outside.focus());
  opening.invoker.remove();
  expect(view.result.current()).toBe(false);
});

test.each([
  {
    name: "a connected caller's target wins",
    removeInvoker: false,
    restore: "target",
    expected: "target",
  },
  {
    name: "a caller's veto moves no focus",
    removeInvoker: false,
    restore: "veto",
    expected: false,
  },
  {
    name: "no caller's target asks for the default return",
    removeInvoker: false,
    restore: "none",
    expected: true,
  },
  {
    name: "a disconnected caller's target asks for the default return",
    removeInvoker: false,
    restore: "gone",
    expected: true,
  },
  {
    name: "a removed invoker hands the focus to its marked successor",
    removeInvoker: true,
    restore: "none",
    expected: "successor",
  },
  {
    name: "a disconnected caller's target falls back to the successor",
    removeInvoker: true,
    restore: "gone",
    expected: "successor",
  },
] as const)("final focus inside the popup: $name", ({ removeInvoker, restore, expected }) => {
  const opening = scene();
  const { invoker, inside, successor, target } = opening;
  if (restore === "gone") target.remove();
  const view = opened(opening, () =>
    restore === "veto" ? false : restore === "none" ? undefined : target
  );
  act(() => inside.focus());
  if (removeInvoker) invoker.remove();
  expect(view.result.current()).toBe(
    expected === "target" ? target : expected === "successor" ? successor : expected
  );
});

test("final focus captures a new invoker and successor for every opening", () => {
  const first = scene();
  const second = scene();
  const view = opened(first);
  act(() => first.inside.focus());
  first.invoker.remove();
  expect(view.result.current()).toBe(first.successor);
  view.rerender({ open: false });
  first.popup.setAttribute("data-closed", "");
  act(() => second.invoker.focus());
  view.rerender({ open: true });
  second.popup.removeAttribute("data-closed");
  act(() => second.inside.focus());
  second.invoker.remove();
  expect(view.result.current()).toBe(second.successor);
});

for (const [mark, marked] of [
  ["isComposing", { isComposing: true }],
  ["key code 229", { keyCode: 229 }],
] as const) {
  for (const key of [" ", "Enter"]) {
    test(`${key === " " ? "Space" : key} that an input method takes, marked by ${mark}, presses no item of a menu; the same key alone does`, () => {
      const presses: string[] = [];
      render(
        <Menu open>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup aria-label="Actions">
            <MenuItem closeOnClick={false} onClick={() => presses.push("Pin")}>
              Pin
            </MenuItem>
            <MenuCheckboxItem onClick={() => presses.push("Watch")}>Watch</MenuCheckboxItem>
          </MenuPopup>
        </Menu>
      );
      const items = [
        screen.getByRole("menuitem", { name: "Pin" }),
        screen.getByRole("menuitemcheckbox", { name: "Watch" }),
      ];
      for (const item of items) fireEvent.keyDown(item, { ...marked, key });
      expect(presses).toEqual([]);
      for (const item of items) fireEvent.keyDown(item, { key });
      expect(presses).toEqual(["Pin", "Watch"]);
    });
  }
}
