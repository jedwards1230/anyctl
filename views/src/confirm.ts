/**
 * @file The confirm View: one write, shown before it is sent.
 *
 * Rules that keep it safe to press the button:
 * - it sends exactly the previewed arguments, through the write tool itself;
 * - it looks again first, and stops if what is there has changed;
 * - one press sends at most once, and nothing is ever resent by itself;
 * - a missing answer is reported as unknown, never as a failure;
 * - it never says that nothing was sent before: a reopened chat replays the old
 *   preview, and this page can't know what happened since.
 */

import { button, el } from "./dom";
import {
  afterwards,
  doneTitle,
  fieldLabel,
  kindOf,
  optionsOf,
  placeOf,
  requestText,
  rowsOf,
  sameAsShown,
  sendLabel,
  thingOf,
  titleOf,
  type About,
  type Outcome,
  type WritePreview,
} from "./preview";

export interface ConfirmHost {
  /** Run the preview again. Rejects when that isn't possible. */
  look(p: WritePreview): Promise<WritePreview>;
  /** Call the write tool. Missing when the host doesn't let apps call tools. */
  send?(p: WritePreview): Promise<Outcome>;
  /** Tell the model what the person decided. */
  report(text: string): void;
}

/** An older preview may come from a reopened chat, so it is read again on open. */
const LIVE_MS = 5_000;
/** Rows shown before "Show N more". */
const FIRST_ROWS = 8;
/** How long a check counts, so the second press after a warning sends. */
const FRESH_MS = 60_000;
/** Keeps a double click from pressing a button that just appeared. */
const SETTLE_MS = 800;

export function mountConfirm(root: HTMLElement, first: WritePreview, about: About, host: ConfirmHost): void {
  const { service } = about;
  let p = first;
  let busy = false;
  /** Set when the person was warned about the values now on screen. */
  let warnedAt = 0;
  /** Counts pages shown, so a late answer never replaces a newer page. */
  let pages = 0;

  function show(...parts: (Node | string)[]): void {
    const page = el("div", "lc-page lc-confirm", ...parts);
    root.replaceChildren(page);
    pages++;
  }

  function review(notice?: string): void {
    busy = false;
    const kind = kindOf(p);
    const rows = rowsOf(p);
    const cur = p.current;
    const left = cur.left_out ?? [];
    // Deleting something unseen deserves a second look.
    const unknown = kind === "delete" ? alertBox : (text: string) => el("p", "lc-why", text);
    const options = optionsOf(p);
    const head = el("p", "lc-head", titleOf(p, about));
    head.tabIndex = -1;

    const actions = el("div", "lc-buttons");
    if (host.send) {
      const go = button(kind === "delete" ? "lc-ask lc-danger" : "lc-ask lc-go", sendLabel(p), () => void press(go));
      if (notice) {
        go.disabled = true;
        setTimeout(() => (go.disabled = busy), SETTLE_MS);
      }
      actions.append(go, button("lc-ask", "Don't send", decline));
    } else {
      actions.append(el("p", "lc-muted", "This app can't send it from here. Ask for it in the chat."));
    }

    show(
      head,
      el("p", "lc-muted", kind === "send" && about.purpose ? `In ${service}` : [service, about.purpose ?? placeOf(p)].filter(Boolean).join(": ")),
      ...(options ? [el("p", "lc-why", options)] : []),
      ...(notice ? [alertBox(notice)] : []),
      ...(cur.known ? [] : [unknown(cur.reason ?? "The current value isn't known."), el("p", "lc-why", "If you already sent this, sending it again repeats it.")]),
      ...(rows.length > 0 ? [table(rows, cur.known && kind === "change")] : []),
      ...(cur.more ? [el("p", "lc-muted", `And ${cur.more} more that aren't listed here.`)] : []),
      ...(cur.unchanged && kind === "change" ? [el("p", "lc-muted lc-small", sameText(cur.unchanged, rows.length > 0))] : []),
      ...(cur.note ? [el("p", "lc-muted lc-small", cur.note)] : []),
      ...(left.length > 0
        ? [alertBox(`This leaves out ${left.map(fieldLabel).join(", ")}. ${service} may clear ${left.length === 1 ? "it" : "them"}.`)]
        : []),
      ...(p.warnings ?? []).map((w) => alertBox(w)),
      exact(),
      actions,
    );
    if (notice) head.focus({ preventScroll: true });
  }

  function exact(): HTMLElement {
    const pre = el("pre", "lc-panel lc-text lc-request", requestText(p));
    pre.tabIndex = 0;
    return el("details", "lc-exact", el("summary", "", "Exact request"), pre);
  }

  function table(rows: ReturnType<typeof rowsOf>, compare: boolean): HTMLElement {
    const list = el("dl", "lc-diff");
    const add = (row: (typeof rows)[number]): void => {
      const name = el("dt", "", fieldLabel(row.field));
      const value = el("dd", "");
      if (compare && row.from !== undefined) {
        // Spoken order matters more than the strike-through a reader can't hear.
        value.append(el("span", "lc-sr", "from "), el("s", "", row.from), el("span", "lc-sr", " to"), " \u2192 ");
      }
      value.append(el("span", compare ? "lc-to" : "", row.to));
      list.append(el("div", "", name, value));
    };
    const first = rows.length > FIRST_ROWS + 1 ? FIRST_ROWS : rows.length;
    rows.slice(0, first).forEach(add);
    if (first === rows.length) return list;
    const more = button("lc-ask", `Show ${rows.length - first} more`, () => {
      rows.slice(first).forEach(add);
      // A list this long would push the buttons past the host's height limit.
      list.classList.add("lc-long");
      list.tabIndex = 0;
      list.focus({ preventScroll: true });
      more.remove();
    });
    return el("div", "lc-rows", list, more);
  }

  async function press(go: HTMLButtonElement): Promise<void> {
    if (busy || !host.send) return;
    busy = true;
    for (const b of root.querySelectorAll("button")) b.disabled = true;

    if (Date.now() - warnedAt > FRESH_MS) {
      go.textContent = "Checking…";
      let again: WritePreview;
      try {
        again = await host.look(p);
      } catch (err) {
        warnedAt = Date.now();
        console.error("anyctl confirm: the check before sending failed", err);
        review("The current value couldn't be checked again, so this wasn't sent. Press again to send it anyway.");
        return;
      }
      if (!sameAsShown(p, again)) {
        const lost = p.current.known && !again.current.known && !again.current.missing;
        p = again;
        warnedAt = Date.now();
        review(
          lost
            ? "The current value can't be read any more, so this wasn't sent."
            : "This changed after the preview was made, so it wasn't sent. Below is what is there now.",
        );
        return;
      }
    }

    warnedAt = 0;
    const sent = p;
    show(
      status("Waiting for an answer", "Your chat app may ask you to approve it first."),
      exact(),
    );
    finish(sent, await host.send(sent));
  }

  function finish(sent: WritePreview, out: Outcome): void {
    busy = false;
    const what = `${sent.tool} (${sent.request.method} ${titleSubject(sent)})`;
    switch (out.state) {
      case "accepted": {
        host.report(`The user sent ${what} from the preview and ${service} accepted it. Don't send it again.`);
        if (!sent.current.known) {
          show(status(doneTitle(sent, about), `${service} accepted it.`), ...answer(out.text));
          return;
        }
        show(status(`${service} accepted it`, `Checking ${thingOf(sent, about)} now…`), ...answer(out.text));
        const done = (again?: WritePreview): void => {
          const after = afterwards(sent, again, about);
          root.querySelector(".lc-status")?.replaceWith(status(after.head, after.text, after.ok ? "" : "lc-tone-warn"));
        };
        host.look(sent).then(done, () => done());
        return;
      }
      case "refused":
        host.report(`The user sent ${what} from the preview and ${service} refused it: ${out.text}`);
        show(
          status(`${service} refused it`, `It didn't ${VERB[kindOf(sent)]} ${thingOf(sent, about)}.`, "lc-tone-bad"),
          ...answer(out.text),
          row(button("lc-ask", "Check again", () => void lookAgain())),
        );
        return;
      case "not-sent":
        host.report(`${what} was not sent: ${out.text}`);
        show(
          status("This wasn't sent", `It was stopped before it reached ${service}.`),
          ...answer(out.text, "The reason"),
          row(button("lc-ask", "Check again", () => void lookAgain())),
        );
        return;
      case "unknown":
        host.report(`The user sent ${what} from the preview, but no clear answer came back, so it may or may not have happened. Check before sending it again.`);
        show(
          status(
            "The result is unknown",
            `No clear answer came back for ${thingOf(sent, about)}. If you declined it, it wasn't sent. Otherwise it may have gone through, so check before you send it again.`,
            "lc-tone-warn",
          ),
          ...answer(out.text),
          row(
            button("lc-ask", "Check again", () =>
              void lookAgain("You sent this once and got no clear answer. Sending it again may do it twice."),
            ),
          ),
        );
    }
  }

  function decline(): void {
    if (busy) return;
    host.report(`The user chose not to send ${p.tool} (${p.request.method} ${titleSubject(p)}). It wasn't sent from here just now.`);
    show(row(button("lc-ask", "‹ Back to the preview", () => void lookAgain())), status("You didn't send it", "You can leave it like this."));
  }

  /** Preview it anew. Only ever a read. */
  async function lookAgain(notice?: string): Promise<void> {
    if (busy) return;
    busy = true;
    for (const b of root.querySelectorAll("button")) b.disabled = true;
    try {
      p = await host.look(p);
      review(notice);
    } catch (err) {
      busy = false;
      console.error("anyctl confirm: the preview failed", err);
      show(
        status("The preview didn't work", `${service} may not be reachable. This check sent nothing.`, "lc-tone-bad"),
        row(button("lc-ask", "Try again", () => void lookAgain(notice))),
      );
    }
  }

  /** A reopened chat replays an old preview: show what is there now instead. */
  async function refresh(): Promise<void> {
    const page = pages;
    let again: WritePreview;
    try {
      again = await host.look(p);
    } catch {
      return; // Pressing the button checks again, and says so when that fails.
    }
    if (busy || pages !== page || sameAsShown(p, again)) return;
    if (kindOf(p) === "delete" && p.current.known && again.current.missing) {
      show(status(`${thingOf(p, about)} is gone`, "It was there when this preview was made. There is nothing left to delete."));
      return;
    }
    p = again;
    review("This changed after the preview was made. Below is what is there now.");
  }

  review();
  const age = Date.now() - Date.parse(p.created_at ?? "");
  if (!(age >= 0 && age < LIVE_MS) && (p.current.known || p.current.missing)) void refresh();
}

const VERB = { change: "change", delete: "delete", send: "accept" };

function sameText(n: number, others: boolean): string {
  if (!others) return "It already has every value this would set.";
  return n === 1 ? "1 other field stays the same." : `${n} other fields stay the same.`;
}

function titleSubject(p: WritePreview): string {
  return p.current.label ?? p.request.url;
}

function status(head: string, text = "", tone = ""): HTMLElement {
  const title = el("p", `lc-head ${tone}`.trim(), head);
  const box = el("div", "lc-status", title, ...(text ? [el("p", "lc-muted", text)] : []));
  box.setAttribute("role", "status");
  return box;
}

function alertBox(text: string): HTMLElement {
  const box = el("p", "lc-problems", text);
  box.setAttribute("role", "note");
  return box;
}

function row(...buttons: HTMLElement[]): HTMLElement {
  return el("div", "lc-buttons", ...buttons);
}

function answer(text: string, title = "The answer"): HTMLElement[] {
  const t = text.trim();
  if (t === "" || t === "null") return [];
  const pre = el("pre", "lc-panel lc-text lc-request", t.length > 20_000 ? `${t.slice(0, 20_000)}…` : t);
  pre.tabIndex = 0;
  return [el("details", "lc-exact", el("summary", "", title), pre)];
}
