/**
 * @file The grouped view of a list: a total per group, then a group's rows,
 * then one row. summary.ts decides what can be grouped and added up; this file
 * only draws it. Each step replaces the last, and going back puts the previous
 * one back as it was, with its scroll position and focus.
 */

import { el } from "./dom";
import {
  formatClock,
  guessPrimary,
  humanizeKey,
  isEmpty,
  timeOf,
  toneFor,
} from "./format";
import {
  addUp,
  describeProblems,
  groupRows,
  measureLabel,
  measureText,
  rowCount,
  rowProblem,
  type Group,
  type Row,
  type Summary,
} from "./summary";
import {
  cut,
  growing,
  line,
  nameOf,
  pagesIn,
  problemText,
  rowPage,
  withTable,
  type ListParts,
} from "./pages";

/** Long lists start short and grow on request. */
const FIRST_GROUPS = 12;
const FIRST_ROWS = 6;
const MORE_ROWS = 18;
const DAY_MS = 86_400_000;

export function renderExplorer(rows: Row[], summary: Summary, parts: ListParts): HTMLElement {
  let { by, sum } = summary;
  const root = el("div", "lc-explore");

  const pages = pagesIn(root);

  // --- Groups ------------------------------------------------------------

  function groupsPage(toTable: HTMLElement): HTMLElement {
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
      toTable,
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
      () => pages.open(groupPage(group)),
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
        () => pages.open(onePage(group, row, [when, name])),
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
      pages.back("All rows"),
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

  function onePage(group: Group, row: Row, title: (string | undefined)[]): HTMLElement {
    const text = title.filter((t) => t !== undefined).join(", ") || "Row";
    return rowPage(rows, row, parts, pages.back(`Back to ${groupTitle(group)}`), text);
  }

  // --- Values ------------------------------------------------------------

  function momentOf(row: Row): number {
    return summary.time === undefined ? 0 : (timeOf(summary.time, row[summary.time]) ?? 0);
  }

  function whenText(row: Row, withDay: boolean): string | undefined {
    const ms = momentOf(row);
    return ms > 0 ? formatClock(ms, withDay) : undefined;
  }

  const views = withTable(root, parts, "Summary", groupsPage);
  if (summary.open) views.showView();
  else views.showTable();
  return root;
}

function numberIn(row: Row, key: string): number {
  const value = row[key];
  return typeof value === "number" ? value : 0;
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
