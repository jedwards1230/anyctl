/**
 * @file The parts that every step-by-step view of a list shares: pages that
 * replace each other and go back, clickable lines, lists that grow, and the
 * page for one row.
 */

import { button, el } from "./dom";
import { formatValue, humanizeKey, isEmpty } from "./format";
import { describeRow, type Row } from "./summary";

/** What a list view needs from render.ts, which knows the hints and the host. */
export interface ListParts {
  /** The same rows as a table, with `toView` in its toolbar to come back. */
  table(toView: HTMLElement): HTMLElement;
  /** All fields of one row. */
  record(row: Row): HTMLElement;
  /** Loads more about a row from another tool, when the manifest names one. */
  drill(row: Row): (() => Promise<HTMLElement>) | undefined;
  ask?(text: string): Promise<boolean>;
  /** How many rows exist, when the list holds fewer. */
  declaredTotal?: number;
  drillField?: string;
}

export interface Pages {
  /** Replace the current page, which `back` restores with its scroll and focus. */
  open(page: HTMLElement): void;
  back(label: string): HTMLElement;
}

export function pagesIn(root: HTMLElement): Pages {
  interface Step {
    page: HTMLElement;
    focus: Element | null;
    scrolled: [Element, number][];
  }
  const steps: Step[] = [];

  function goBack(): void {
    const step = steps.pop();
    if (!step) return;
    root.replaceChildren(step.page);
    for (const [node, top] of step.scrolled) node.scrollTop = top;
    if (step.focus instanceof HTMLElement) step.focus.focus({ preventScroll: true });
  }

  return {
    open(page) {
      const last = root.firstElementChild as HTMLElement;
      steps.push({
        page: last,
        focus: document.activeElement,
        scrolled: [...last.querySelectorAll(".lc-scroll")].map((n) => [n, n.scrollTop]),
      });
      root.replaceChildren(page);
      page.querySelector("button")?.focus({ preventScroll: true });
    },
    back: (label) => button("lc-back", `‹ ${label}`, goBack),
  };
}

/**
 * Two ways to see the same rows, each with a button for the other. `view` is
 * the label of the button that leads back from the table.
 */
export function withTable(
  root: HTMLElement,
  parts: ListParts,
  view: string,
  draw: (toTable: HTMLElement) => HTMLElement,
): { showView(): void; showTable(): void } {
  let table: HTMLElement | undefined;
  let page: HTMLElement | undefined;

  function showTable(): void {
    table ??= parts.table(button("lc-btn", view, showView));
    swap(table, view);
  }

  function showView(): void {
    page ??= draw(button("lc-btn lc-to-table", "Table", showTable));
    swap(page, "Table");
  }

  /** Switch layout, keeping the keyboard on the button that switches back. */
  function swap(to: HTMLElement, toggle: string): void {
    const byUser = root.contains(document.activeElement);
    root.replaceChildren(to);
    if (!byUser) return;
    [...to.querySelectorAll("button")]
      .find((b) => b.textContent === toggle)
      ?.focus({ preventScroll: true });
  }

  return { showView, showTable };
}

/** Everything about one row, and a button to ask about it. */
export function rowPage(
  rows: Row[],
  row: Row,
  parts: ListParts,
  back: HTMLElement,
  title: string,
  /** Shown beside the fields. */
  picture?: HTMLElement,
): HTMLElement {
  const body = el("div", "lc-row-body lc-scroll");
  const fields = el("div");
  if (picture) body.append(el("div", "lc-beside", picture, fields));
  else body.append(fields);

  const drill = parts.drill(row);
  if (drill) {
    fields.append(el("p", "lc-muted", "Loading…"));
    drill().then(
      (content) => fields.replaceChildren(content),
      (err: unknown) =>
        // The row itself is still worth showing.
        fields.replaceChildren(
          el("p", "lc-tone-bad", err instanceof Error ? err.message : String(err)),
          parts.record(row),
        ),
    );
  } else {
    fields.append(parts.record(row));
  }

  const page = el("div", "lc-page", back, el("p", "lc-head", title), body);
  const ask = parts.ask;
  if (ask) {
    const note = el("p", "lc-muted lc-small");
    note.setAttribute("role", "status");
    const send = button("lc-ask", "Ask about this row", () => {
      send.disabled = true;
      const text = `Tell me more about the row where ${describeRow(rows, row, [parts.drillField])}.`;
      void ask(text).then((sent) => {
        note.textContent = sent ? "Sent to the chat." : "The chat didn't take the message. Try again.";
        send.disabled = sent;
      });
    });
    page.append(send, note);
  }
  return page;
}

export function nameOf(row: Row, key: string | undefined): string | undefined {
  if (key === undefined || isEmpty(row[key]) || typeof row[key] === "object") return undefined;
  return formatValue(key, row[key]).text;
}

/** "Failure" for a status, "Reachable: No" for a flag, "Error" for a sentence. */
export function problemText({ key, value }: { key: string; value: unknown }): string {
  const text = formatValue(key, value).text;
  if (typeof value === "boolean") return `${humanizeKey(key)}: ${text}`;
  return text.length <= 24 ? text.charAt(0).toUpperCase() + text.slice(1) : humanizeKey(key);
}

/** One full-width button per group or row. */
export function line(onClick: () => void, ...children: (HTMLElement | false)[]): HTMLElement {
  const btn = button("lc-line", "", onClick);
  const chevron = el("span", "lc-muted", "›");
  chevron.setAttribute("aria-hidden", "true");
  btn.append(...children.filter((c) => c !== false), chevron);
  return btn;
}

export function cut(text: string): HTMLElement {
  const span = el("span", "lc-cut", text);
  span.title = text;
  return span;
}

/** Fill `list` with the first items, and a button that adds more. */
export function growing<T>(
  list: HTMLElement,
  items: T[],
  first: number,
  step: number,
  draw: (item: T) => HTMLElement,
): void {
  list.replaceChildren();
  const grow = (from: number, to: number): void => {
    const added = items.slice(from, to).map(draw);
    list.append(...added);
    if (items.length > to) {
      const more = button("lc-btn lc-more", `Show ${Math.min(step, items.length - to)} more`, () => {
        more.remove();
        grow(to, to + step);
      });
      list.append(more);
    }
    if (from > 0) added[0]?.focus({ preventScroll: true });
  };
  grow(0, first);
}
