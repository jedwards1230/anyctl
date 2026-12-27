/**
 * @file The grouped view of a list: a total per group, then a group's rows,
 * then one row. summary.ts decides what can be grouped and added up; this file
 * only draws it. Each step replaces the last, and going back puts the previous
 * one back as it was, with its scroll position and focus.
 */

import { button, el } from "./dom";
import {
  formatClock,
  formatValue,
  guessPrimary,
  humanizeKey,
  isEmpty,
  timeOf,
  toneFor,
} from "./format";
import {
  addUp,
  describeProblems,
  describeRow,
  groupRows,
  measureLabel,
  measureText,
  rowCount,
  rowProblem,
  type Group,
  type Row,
  type Summary,
} from "./summary";

export interface ExplorerParts {
  /** The same rows as a table, with `toSummary` in its toolbar. */
  table(toSummary: HTMLElement): HTMLElement;
  /** All fields of one row. */
  record(row: Row): HTMLElement;
  /** Loads more about a row from another tool, when the manifest names one. */
  drill(row: Row): (() => Promise<HTMLElement>) | undefined;
  ask?(text: string): Promise<boolean>;
  /** How many rows exist, when the list holds fewer. */
  declaredTotal?: number;
  drillField?: string;
}

/** Long lists start short and grow on request. */
const FIRST_GROUPS = 12;
const FIRST_ROWS = 6;
const MORE_ROWS = 18;
const DAY_MS = 86_400_000;

export function renderExplorer(rows: Row[], summary: Summary, parts: ExplorerParts): HTMLElement {
  let { by, sum } = summary;
  const root = el("div", "lc-explore");

  // --- Steps -------------------------------------------------------------

  interface Step {
    page: HTMLElement;
    focus: Element | null;
    scrolled: [Element, number][];
  }
  const steps: Step[] = [];

  function open(page: HTMLElement): void {
    const last = root.firstElementChild as HTMLElement;
    steps.push({
      page: last,
      focus: document.activeElement,
      scrolled: [...last.querySelectorAll(".lc-scroll")].map((n) => [n, n.scrollTop]),
    });
    root.replaceChildren(page);
    page.querySelector("button")?.focus({ preventScroll: true });
  }

  function back(): void {
    const step = steps.pop();
    if (!step) return;
    root.replaceChildren(step.page);
    for (const [node, top] of step.scrolled) node.scrollTop = top;
    if (step.focus instanceof HTMLElement) step.focus.focus({ preventScroll: true });
  }

  const backButton = (label: string): HTMLElement => button("lc-back", `‹ ${label}`, back);

  // --- Groups ------------------------------------------------------------

  function groupsPage(): HTMLElement {
    const head = el("p", "lc-head");
    head.setAttribute("aria-live", "polite");
    const list = el("div", "lc-rows lc-scroll");

    const draw = (): void => {
      const total = measureText(sum, addUp(rows, sum));
      head.textContent =
        sum === undefined ? rowCount(rows.length) : `${measureLabel(sum)} adds up to ${total}`;
      const groups = groupRows(rows, by, sum);
      const top = Math.max(...groups.map((g) => Math.abs(g.total)));
      growing(list, groups, FIRST_GROUPS, FIRST_GROUPS, (group) => groupLine(group, top));
    };

    const controls = el("div", "lc-controls");
    if (summary.measures.length > 0) {
      controls.append(
        picker("Add up", "Add up", [...summary.measures, undefined], sum, measureLabel, (key) => {
          sum = key;
          draw();
        }),
      );
    }
    controls.append(
      picker(
        summary.measures.length > 0 ? "by" : "Count rows by",
        "Group by",
        summary.categories,
        by,
        (key) => humanizeKey(key),
        (key) => {
          by = key;
          draw();
        },
      ),
      button("lc-btn lc-to-table", "Table", showTable),
    );

    draw();
    const page = el("div", "lc-page", head);
    const facts = [rowCount(rows.length), describeProblems(rows)].filter((f) => f !== undefined);
    page.append(el("p", "lc-muted", facts.join(", ")));
    if (parts.declaredTotal !== undefined) {
      const all = rowCount(parts.declaredTotal);
      page.append(
        el("p", "lc-tone-warn", `This result holds ${rows.length} of ${all}, so totals cover only those.`),
      );
    }
    page.append(controls, list);
    return page;
  }

  function groupLine(group: Group, top: number): HTMLElement {
    const bar = el("span", group.total < 0 ? "lc-bar lc-bar-below" : "lc-bar");
    // Small is still visible; nothing is not.
    bar.style.width = group.total === 0 ? "0" : `max(2px, ${(Math.abs(group.total) / top) * 100}%)`;
    return line(
      () => open(groupPage(group)),
      el(
        "span",
        "lc-group",
        cut(group.label),
        el("span", "lc-value", measureText(sum, group.total)),
        bar,
      ),
    );
  }

  // --- One group ---------------------------------------------------------

  function groupPage(group: Group): HTMLElement {
    const measure = sum;
    const sorted = [...group.rows].sort((a, b) =>
      measure !== undefined ? numberIn(b, measure) - numberIn(a, measure) : momentOf(b) - momentOf(a),
    );
    const times = sorted.map(momentOf).filter((ms) => ms > 0);
    const spansDays = times.length > 0 && Math.max(...times) - Math.min(...times) > DAY_MS;
    const label = rowLabelKey(group);

    const list = el("div", "lc-rows lc-scroll");
    growing(list, sorted, FIRST_ROWS, MORE_ROWS, (row) => {
      const when = whenText(row, spansDays);
      const name = nameOf(row, label);
      const problem = rowProblem(row);
      return line(
        () => open(rowPage(group, row, [when, name])),
        when !== undefined && el("span", "lc-muted lc-when", when),
        cut(name ?? "Row"),
        problem !== undefined &&
          el("span", `lc-flag lc-tone-${toneFor(problem.key, problem.value)}`, problemText(problem)),
        measure !== undefined &&
          el("span", "lc-value", isEmpty(row[measure]) ? "–" : measureText(measure, numberIn(row, measure))),
      );
    });

    const facts = [rowCount(group.rows.length)];
    if (measure !== undefined) {
      facts.push(`${measureLabel(measure).toLowerCase()} ${measureText(measure, group.total)}`);
    }
    return el(
      "div",
      "lc-page",
      backButton("All rows"),
      el("p", "lc-head", groupTitle(group)),
      el("p", "lc-muted", facts.join(", ")),
      list,
    );
  }

  /** "Yes" says nothing without its question. */
  function groupTitle(group: Group): string {
    const bare = typeof group.rows[0]![by] === "boolean" || isEmpty(group.rows[0]![by]);
    return bare ? `${humanizeKey(by)}: ${group.label}` : group.label;
  }

  /** What tells the rows of a group apart: a name, else another grouping. */
  function rowLabelKey(group: Group): string | undefined {
    const keys = Object.keys(rows[0] ?? {}).filter((key) => key !== by);
    // A status is no name, and a failed one is flagged on the line anyway.
    const isStatus = (key: string): boolean => rows.some((row) => toneFor(key, row[key]) !== undefined);
    const others = summary.categories.filter((key) => key !== by && !isStatus(key));
    const candidates = [guessPrimary(keys), parts.drillField, ...others].filter((k) => k !== undefined);
    const differs = (key: string): boolean =>
      group.rows.some((row) => row[key] !== group.rows[0]![key]);
    return candidates.find(differs) ?? candidates[0];
  }

  // --- One row -----------------------------------------------------------

  function rowPage(group: Group, row: Row, title: (string | undefined)[]): HTMLElement {
    const body = el("div", "lc-row-body lc-scroll");
    const drill = parts.drill(row);
    if (drill) {
      body.append(el("p", "lc-muted", "Loading…"));
      drill().then(
        (content) => body.replaceChildren(content),
        (err: unknown) =>
          // The row itself is still worth showing.
          body.replaceChildren(
            el("p", "lc-tone-bad", err instanceof Error ? err.message : String(err)),
            parts.record(row),
          ),
      );
    } else {
      body.append(parts.record(row));
    }

    const page = el(
      "div",
      "lc-page",
      backButton(`Back to ${groupTitle(group)}`),
      el("p", "lc-head", title.filter((t) => t !== undefined).join(", ") || "Row"),
      body,
    );
    const ask = parts.ask;
    if (ask) {
      const send = button("lc-ask", "Ask about this row", () => {
        send.disabled = true;
        const text = `Tell me more about the row where ${describeRow(rows, row, [parts.drillField])}.`;
        void ask(text).then((sent) => {
          send.textContent = sent ? "Sent to the chat" : "Couldn't send. Try again";
          send.disabled = sent;
        });
      });
      page.append(send);
    }
    return page;
  }

  // --- Values ------------------------------------------------------------

  function momentOf(row: Row): number {
    return summary.time === undefined ? 0 : (timeOf(summary.time, row[summary.time]) ?? 0);
  }

  function whenText(row: Row, withDay: boolean): string | undefined {
    const ms = momentOf(row);
    return ms > 0 ? formatClock(ms, withDay) : undefined;
  }

  // --- Table -------------------------------------------------------------

  let table: HTMLElement | undefined;
  let groups: HTMLElement | undefined;

  function showTable(): void {
    table ??= parts.table(button("lc-btn", "Summary", showGroups));
    swap(table, "Summary");
  }

  function showGroups(): void {
    groups ??= groupsPage();
    swap(groups, "Table");
  }

  /** Switch layout, keeping the keyboard on the button that switches back. */
  function swap(page: HTMLElement, toggle: string): void {
    const byUser = root.contains(document.activeElement);
    root.replaceChildren(page);
    if (!byUser) return;
    [...page.querySelectorAll("button")]
      .find((b) => b.textContent === toggle)
      ?.focus({ preventScroll: true });
  }

  if (summary.open) showGroups();
  else showTable();
  return root;
}

function numberIn(row: Row, key: string): number {
  const value = row[key];
  return typeof value === "number" ? value : 0;
}

function nameOf(row: Row, key: string | undefined): string | undefined {
  if (key === undefined || isEmpty(row[key]) || typeof row[key] === "object") return undefined;
  return formatValue(key, row[key]).text;
}

/** "Failure" for a status, "Reachable: No" for a flag, "Error" for a sentence. */
function problemText({ key, value }: { key: string; value: unknown }): string {
  const text = formatValue(key, value).text;
  if (typeof value === "boolean") return `${humanizeKey(key)}: ${text}`;
  return text.length <= 24 ? text.charAt(0).toUpperCase() + text.slice(1) : humanizeKey(key);
}

/** One full-width button per group or row. */
function line(onClick: () => void, ...children: (HTMLElement | false)[]): HTMLElement {
  const btn = button("lc-line", "", onClick);
  const chevron = el("span", "lc-muted", "›");
  chevron.setAttribute("aria-hidden", "true");
  btn.append(...children.filter((c) => c !== false), chevron);
  return btn;
}

function cut(text: string): HTMLElement {
  const span = el("span", "lc-cut", text);
  span.title = text;
  return span;
}

/** Fill `list` with the first items, and a button that adds more. */
function growing<T>(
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

function picker<T extends string | undefined>(
  label: string,
  name: string,
  keys: T[],
  current: T,
  text: (key: T) => string,
  onPick: (key: T) => void,
): HTMLElement {
  const select = el("select", "lc-select", ...keys.map((key) => el("option", "", text(key))));
  select.setAttribute("aria-label", name);
  select.selectedIndex = keys.indexOf(current);
  select.addEventListener("change", () => onPick(keys[select.selectedIndex]!));
  return el("label", "", label, select);
}
