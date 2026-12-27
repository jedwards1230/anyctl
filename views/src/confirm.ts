/**
 * @file The confirm View: one write, shown before it is sent.
 *
 * Rules that keep it safe to press the button:
 * - it sends exactly the previewed arguments, through the write tool itself;
 * - it looks again first, and stops if what is there has changed;
 * - one press sends at most once, and nothing is ever resent by itself;
 * - a missing answer is reported as unknown, never as a failure.
 */

import { button, el } from "./dom";
import {
  afterwards,
  fieldLabel,
  kindOf,
  requestText,
  rowsOf,
  sameAsShown,
  sendLabel,
  titleOf,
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

/** After this, an old preview in a reopened chat may have been sent already. */
const OLD_MS = 10 * 60_000;
/** How long a check counts, so the second press after a warning sends. */
const FRESH_MS = 60_000;
/** Keeps a double click from pressing a button that just appeared. */
const SETTLE_MS = 800;

export function mountConfirm(root: HTMLElement, first: WritePreview, service: string, host: ConfirmHost, purpose = `In ${service}`): void {
  let p = first;
  let busy = false;
  /** Set when the person was warned about the values now on screen. */
  let warnedAt = 0;

  function show(...parts: (Node | string)[]): void {
    const page = el("div", "lc-page lc-confirm", ...parts);
    root.replaceChildren(page);
  }

  function review(notice?: string): void {
    busy = false;
    const kind = kindOf(p);
    const rows = rowsOf(p);
    const cur = p.current;
    const left = cur.left_out ?? [];
    // Deleting something unseen deserves a second look.
    const unknown = kind === "delete" ? alertBox : (text: string) => el("p", "lc-why", text);
    const head = el("p", "lc-head", titleOf(p));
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
      el("p", "lc-muted", notice ? `${purpose}.` : `${purpose}. Nothing has been sent yet.`),
      ...(notice ? [alertBox(notice)] : []),
      ...(cur.known ? [] : [unknown(cur.reason ?? "The current value isn't known.")]),
      ...(rows.length > 0 ? [table(rows, cur.known && kind === "change")] : []),
      ...(cur.more ? [el("p", "lc-muted", `And ${cur.more} more, in the exact request.`)] : []),
      ...(cur.unchanged && kind === "change" ? [el("p", "lc-muted lc-small", sameText(cur.unchanged, rows.length > 0))] : []),
      ...(cur.note ? [el("p", "lc-muted lc-small", cur.note)] : []),
      ...(left.length > 0
        ? [alertBox(`The request leaves out ${left.map(fieldLabel).join(", ")}. A PUT usually replaces the whole record, so ${left.length === 1 ? "it" : "they"} may be cleared.`)]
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
    const list = el("dl", "lc-diff lc-scroll");
    for (const row of rows) {
      const name = el("dt", "", fieldLabel(row.field));
      name.title = row.field;
      const value = el("dd", "");
      if (compare && row.from !== undefined) {
        // Spoken order matters more than the strike-through a reader can't hear.
        value.append(el("span", "lc-sr", "from "), el("s", "", row.from), el("span", "lc-sr", " to"), " \u2192 ");
      }
      value.append(el("span", compare ? "lc-to" : "", row.to));
      list.append(el("div", "", name, value));
    }
    if (rows.length > 8) list.tabIndex = 0;
    return list;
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
        review(`The current value couldn't be checked again, so nothing was sent. ${message(err)} Press again to send it anyway.`);
        return;
      }
      if (!sameAsShown(p, again)) {
        const lost = p.current.known && !again.current.known && !again.current.missing;
        p = again;
        warnedAt = Date.now();
        review(
          lost
            ? "The current value can't be read any more, so nothing was sent."
            : "This changed after the preview was made, so nothing was sent. Below is what is there now.",
        );
        return;
      }
    }

    warnedAt = 0;
    const sent = p;
    show(
      status("Waiting for an answer", `Your chat app may ask you to approve ${sent.tool} first.`),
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
        const check = el("p", "lc-muted", sent.current.known ? "Checking what is there now…" : "There is nothing to read back for this request.");
        const box = status(`${service} accepted it`);
        box.append(check);
        show(box, ...answer(out.text));
        if (!sent.current.known) return;
        host.look(sent).then(
          (again) => {
            const after = afterwards(sent, again);
            check.textContent = after?.text ?? "It couldn't be read back afterwards.";
            if (after?.ok === false) check.className = "lc-tone-warn";
          },
          () => (check.textContent = "It couldn't be read back afterwards."),
        );
        return;
      }
      case "refused":
        host.report(`The user sent ${what} from the preview and ${service} refused it: ${out.text}`);
        show(status(`${service} refused it`, out.text, "lc-tone-bad"), row(button("lc-ask", "Look again", () => void lookAgain())));
        return;
      case "not-sent":
        host.report(`${what} was not sent: ${out.text}`);
        show(status("Nothing was sent", out.text), row(button("lc-ask", "Look again", () => void lookAgain())));
        return;
      case "unknown":
        host.report(`The user sent ${what} from the preview, but no clear answer came back, so it may or may not have happened. Check before sending it again.`);
        show(
          status(
            "The result is unknown",
            "No clear answer came back. If you declined it, nothing was sent. Otherwise it may have gone through, so check before you send it again.",
            "lc-tone-warn",
          ),
          ...answer(out.text),
          row(
            button("lc-ask", "See what is there now", () =>
              void lookAgain("You sent this once and got no clear answer. Sending it again may do it twice."),
            ),
          ),
        );
    }
  }

  function decline(): void {
    if (busy) return;
    host.report(`The user chose not to send ${p.tool} (${p.request.method} ${titleSubject(p)}). Nothing was sent.`);
    show(status("Nothing was sent", "You can close this or go back to it."), row(button("lc-ask", "Review it again", () => void lookAgain())));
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
      show(status("The preview failed", `Nothing was sent now. ${message(err)}`, "lc-tone-bad"), row(button("lc-ask", "Try the preview again", () => void lookAgain(notice))));
    }
  }

  const age = Date.now() - Date.parse(p.created_at ?? "");
  review(age > OLD_MS ? "This preview is not new. If you already sent it, sending it again repeats it." : undefined);
}

function sameText(n: number, others: boolean): string {
  if (!others) return "The record already has what the request sets.";
  return n === 1 ? "1 other field in the request is the same as now." : `${n} other fields in the request are the same as now.`;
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

function answer(text: string): HTMLElement[] {
  const t = text.trim();
  if (t === "" || t === "null") return [];
  const pre = el("pre", "lc-panel lc-text lc-request", t.length > 20_000 ? `${t.slice(0, 20_000)}…` : t);
  pre.tabIndex = 0;
  return [el("details", "lc-exact", el("summary", "", "The answer"), pre)];
}

function message(err: unknown): string {
  const text = err instanceof Error ? err.message : String(err);
  return /[.!?]$/.test(text) ? text : `${text}.`;
}
