/**
 * @file Host-agnostic rendering for the universal anyctl result View.
 *
 * Any JSON value goes in; the shape decides the layout. An object becomes a
 * list of labelled fields with a section per nested value, a list of objects
 * becomes a table, a list of scalars becomes chips, and anything else falls
 * back to a JSON tree. Labels, units and colours come from format.ts, so
 * nothing here knows about a particular service.
 *
 * Nothing in this module talks to the MCP Apps SDK directly: it needs a DOM
 * container, the already-extracted `result` value, optional `ui` hints, and a
 * small `RenderHost` for the actions only a host can perform.
 */

import { button, el, labelled } from "./dom";
import { renderExplorer } from "./explore";
import { renderLayout } from "./layout-views";
import { layoutFor, type Layout } from "./layouts";
import type { ListParts } from "./pages";
import {
  findProblems,
  formatValue,
  guessPrimary,
  humanizeKey,
  isEmpty,
  isIdLikeKey,
  isPlainObject,
  orderKeys,
  readableKeys,
  toneFor,
  type Problem,
  type Tone,
} from "./format";
import {
  addUp,
  declaredTotal,
  measureLabel,
  measureText,
  rowCount,
  summarize,
  wrappedList,
  type Row,
} from "./summary";
import type { UiHints } from "./types";

export interface DrilldownOutcome {
  ok: boolean;
  /** The record-ish value to render on success (already unwrapped). */
  value?: unknown;
  errorMessage?: string;
}

export interface RenderHost {
  /** Call a server tool by name with the given arguments. Must never throw. */
  callTool(name: string, args: Record<string, unknown>): Promise<DrilldownOutcome>;
  /** Open a link outside the sandboxed frame. Absent = plain anchor behaviour. */
  openLink?(url: string): void;
  /** Post a message to the chat; false when refused. Absent = not offered. */
  ask?(text: string): Promise<boolean>;
}

const NOOP_HOST: RenderHost = {
  async callTool() {
    return { ok: false, errorMessage: "No host available for drilldown." };
  },
};

/** Nested records deeper than this are shown as a JSON tree. */
const MAX_SECTION_DEPTH = 3;
/** A table this short is read, not searched, so it gets no filter box. */
const FILTER_MIN_ROWS = 6;
const MAX_CHIPS = 30;
const MAX_CELL_CHIPS = 3;
const MAX_PROBLEMS = 6;
/** Table text longer than this wraps; past the second limit it is cut off. */
const WRAP_CHARS = 40;
const CLAMP_CHARS = 120;
/** Rows drawn at a time. The filter and sort still cover all of them. */
const PAGE_ROWS = 200;
/** A table this narrow fits as it is, so it gets no column picker. */
const PICKER_MIN_COLUMNS = 4;

// ---------------------------------------------------------------------------
// Entry points
// ---------------------------------------------------------------------------

export function renderResult(
  container: HTMLElement,
  result: unknown,
  hints: UiHints | null | undefined,
  title: string | undefined,
  host: RenderHost = NOOP_HOST,
): void {
  try {
    const ask = host.ask;
    // A chat message has to say which result it is about.
    const named = ask && title ? { ...host, ask: (text: string) => ask(`In "${title}": ${text}`) } : host;
    const formatted = renderBody(result, hints ?? undefined, named);
    container.replaceChildren(
      el("div", "lc-view", renderHeader(result, title, formatted), formatted),
    );
  } catch (err) {
    renderErrorState(container, "This result can't be shown.", err);
  }
}

/**
 * Fallback for when there's no structuredContent at all (older tool result)
 * and the text content isn't JSON: show it as readable text instead of
 * guessing at structure.
 */
export function renderTextResult(container: HTMLElement, text: string, title?: string): void {
  const view = el("div", "lc-view");
  if (title) view.append(el("h1", "lc-title", title));
  view.append(renderText(text));
  container.replaceChildren(view);
}

/** One plain sentence. The cause is in the text result and the log. */
export function renderErrorState(container: HTMLElement, sentence: string, cause?: unknown): void {
  if (cause !== undefined) console.error(`anyctl view: ${sentence}`, cause);
  container.replaceChildren(el("div", "lc-error", sentence));
}

/**
 * One header per result: the title (small, because hosts usually show it too)
 * and the JSON actions, which used to repeat on every nested value.
 */
function renderHeader(result: unknown, title: string | undefined, formatted: HTMLElement): HTMLElement {
  const header = el("header", "lc-header");
  if (title) header.append(el("h1", "lc-title", title));
  if (result === null || result === undefined) return header;

  const actions = el("div", "lc-actions");
  // A result that is already a JSON tree has nothing to toggle to.
  if (!formatted.classList.contains("lc-json")) {
    let tree: HTMLElement | undefined;
    const toggle = button("lc-btn", "JSON", () => {
      const showJson = toggle.getAttribute("aria-pressed") !== "true";
      toggle.setAttribute("aria-pressed", String(showJson));
      tree ??= renderTree(result);
      if (showJson) formatted.replaceWith(tree);
      else tree.replaceWith(formatted);
    });
    toggle.setAttribute("aria-pressed", "false");
    toggle.title = "Show the raw JSON";
    actions.append(toggle);
  }
  if (mayUseClipboard()) {
    const copy = button("lc-btn", "Copy", () => void copyToClipboard(result, copy));
    copy.title = "Copy the result as JSON";
    actions.append(copy);
  }
  header.append(actions);
  return header;
}

// ---------------------------------------------------------------------------
// Shape dispatch
// ---------------------------------------------------------------------------

function isRowList(value: unknown): value is Row[] {
  return Array.isArray(value) && value.length > 0 && value.every(isPlainObject);
}

function isScalarList(value: unknown): value is unknown[] {
  return Array.isArray(value) && value.every((v) => typeof v !== "object" || v === null);
}

function renderBody(result: unknown, hints: UiHints | undefined, host: RenderHost): HTMLElement {
  if (result === null || result === undefined) return renderEmptyState("No data.");
  // With `rows`, the hints describe that list, not the object around it.
  if (hints?.view === "tree" && !(hints.rows && isPlainObject(result))) return renderTree(result);
  if (hints?.view === "table" && Array.isArray(result)) {
    const rows = result.filter(isPlainObject);
    if (rows.length > 0) return renderList(rows, hints, host, 0);
  }
  // Any other hint names a layout this shape can't take; the shape wins.

  if (Array.isArray(result) && result.length === 0) return renderEmptyState("No results.");
  if (isRowList(result)) return renderList(result, hints, host, 0);
  if (isScalarList(result)) return renderScalarList("", result, host);
  if (isPlainObject(result)) return renderRootRecord(result, hints, host);
  if (typeof result === "string") return renderText(result);
  if (typeof result === "object") return renderTree(result);
  return el("div", "lc-scalar", formatValue("", result).text);
}

function renderRootRecord(obj: Row, hints: UiHints | undefined, host: RenderHost): HTMLElement {
  if (Object.values(obj).every(isEmpty)) return renderRecord(obj, hints, host, 0);

  const wrap = el("div", "lc-root");
  const list = wrappedList(obj);
  if (list) {
    const listHints = hintsBelow(hints, list.key);
    // {page, total, rows: [...]} is about its rows: they lead, the rest follows.
    if (layoutFor(list.rows, listHints) || summarize(list.rows, listHints)?.open) {
      wrap.append(renderList(list.rows, listHints, host, 0, declaredTotal(list.rest, list.rows)));
      const rest = Object.entries(list.rest).filter(([, value]) => !isEmpty(value));
      if (rest.length > 0) wrap.append(renderRest(rest));
      return wrap;
    }
  }

  const problems = findProblems(obj);
  // In a short flat record the red field is already in plain sight.
  if (Object.keys(obj).length > FILTER_MIN_ROWS || problems.some((p) => p.path.length > 1)) {
    if (problems.length > 0) wrap.append(renderProblems(problems));
  }
  wrap.append(renderRecord(obj, hints, host, 0));
  return wrap;
}

/** The plain fields around a list, on one muted line. */
function renderRest(fields: [string, unknown][]): HTMLElement {
  const line = el("p", "lc-rest");
  for (const [key, value] of fields) {
    const text = Array.isArray(value) ? value.map(cellText).join(", ") : formatValue(key, value).text;
    const item = el("span", `lc-tone-${toneFor(key, value) ?? "neutral"}`, `${humanizeKey(key)}: ${text}`);
    item.title = key;
    line.append(item);
  }
  return line;
}

/** The hints that apply to the value under `key`, following a `rows` path. */
function hintsBelow(hints: UiHints | undefined, key: string): UiHints | undefined {
  if (typeof hints?.rows !== "string") return undefined;
  const [head, ...rest] = hints.rows.split(".");
  if (head !== key) return undefined;
  const { rows: _, ...own } = hints;
  return rest.length > 0 ? { ...own, rows: rest.join(".") } : own;
}

function renderProblems(problems: Problem[]): HTMLElement {
  const worst = problems.some((p) => p.tone === "bad") ? "bad" : "warn";
  const list = el("ul", `lc-problems lc-problems-${worst}`);
  list.setAttribute("aria-label", "Needs attention");
  for (const p of problems.slice(0, MAX_PROBLEMS)) {
    list.append(el("li", `lc-tone-${p.tone}`, el("strong", "", p.path.join(" › ")), `: ${p.text}`));
  }
  if (problems.length > MAX_PROBLEMS) {
    list.append(el("li", "", `${problems.length - MAX_PROBLEMS} more below`));
  }
  return list;
}

// ---------------------------------------------------------------------------
// Record view
// ---------------------------------------------------------------------------

/**
 * Flat fields first as label/value lines, then one section per nested value,
 * then a single line naming the empty fields.
 */
function renderRecord(
  obj: Row,
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
): HTMLElement {
  const keys = readableKeys(obj);
  const present = keys.filter((k) => !isEmpty(obj[k]));
  const empty = keys.filter((k) => isEmpty(obj[k]));
  const primary = pickPrimary(present, hints?.rows ? undefined : hints);

  const root = el("div", "lc-record");
  const fields = el("dl", "lc-fields");
  const cards = el("div", "lc-cards");
  const sections: HTMLElement[] = [];

  for (const key of orderKeys(present, primary)) {
    const value = obj[key];
    if (isInlineValue(value)) {
      const formatted = formatValue(key, value);
      const dd = el("dd", key === primary ? "lc-primary" : "", renderValue(key, value, host));
      fields.append(labelled("dt", key, formatted.unitInText), dd);
      continue;
    }
    const heading = labelled("h2", key);
    if (Array.isArray(value)) heading.append(el("span", "lc-count", String(value.length)));
    const body = renderNested(key, value, hintsBelow(hints, key), host, depth + 1);
    const section = el("section", "lc-section", heading, body);
    // A small flat object reads best as a card next to its siblings.
    if (isPlainObject(value) && Object.values(value).every(isInlineValue)) cards.append(section);
    else sections.push(section);
  }

  if (fields.childElementCount > 0) root.append(fields);
  if (cards.childElementCount > 0) root.append(cards);
  root.append(...sections);
  if (empty.length > 0) {
    root.append(el("p", "lc-empty-fields", `Empty: ${empty.map((k) => humanizeKey(k)).join(", ")}`));
  }
  if (root.childElementCount === 0) return renderEmptyState("No data.");
  return root;
}

/** Fits on a field's own line: a scalar, or a list of short scalars. */
function isInlineValue(value: unknown): boolean {
  return isScalarList(value) || typeof value !== "object" || value === null;
}

function renderNested(
  key: string,
  value: unknown,
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
): HTMLElement {
  // A value the manifest points at is shown however deep it sits.
  if (depth > MAX_SECTION_DEPTH && !hints) return renderTree(value);
  if (hints?.view === "tree" && !hints.rows) return renderTree(value);
  if (isRowList(value)) return renderList(value, hints, host, depth);
  if (isPlainObject(value)) return renderRecord(value, hints, host, depth);
  if (isScalarList(value)) return renderScalarList(key, value, host);
  return renderTree(value);
}

function pickPrimary(keys: string[], hints: UiHints | undefined): string | undefined {
  return hints?.primary && keys.includes(hints.primary) ? hints.primary : guessPrimary(keys);
}

// ---------------------------------------------------------------------------
// List: grouped, or as a table
// ---------------------------------------------------------------------------

function renderList(
  rows: Row[],
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
  declared?: number,
): HTMLElement {
  const layout = layoutFor(rows, hints);
  if (layout) return renderAsLayout(layout, rows, hints!, host, depth, declared);
  // Deep down there is no room for more than a table, unless the manifest
  // points at this very list.
  const summary = depth <= 1 || hints ? summarize(rows, hints) : undefined;
  if (!summary) return renderTable(rows, hints, host, depth);
  return renderExplorer(rows, summary, {
    ...listParts(hints, host, depth, declared),
    table: (toSummary) => renderTable(rows, hints, host, depth, { measure: summary.sum, toView: toSummary }),
  });
}

function renderAsLayout(
  layout: Layout,
  rows: Row[],
  hints: UiHints,
  host: RenderHost,
  depth: number,
  declared: number | undefined,
): HTMLElement {
  const primary = pickPrimary(unionKeys(rows), hints);
  // The hinted columns stand beside what the layout shows. The table has only them.
  const { columns, dim_unless, total, free, used, online, since } = hints;
  const own = [primary, online, since, total, free, used, dim_unless, ...(columns ?? [])];
  const tableHints: UiHints = columns
    ? { ...hints, columns: [...new Set(own.filter((key) => key !== undefined))] }
    : hints;
  const sortBy = hints.sort?.by;
  const sorted = sortBy === undefined ? rows : sortRows(rows, sortBy, hints.sort?.dir);
  return renderLayout(layout, sorted, primary, hints, {
    ...listParts(hints, host, depth, declared),
    table: (toView) => renderTable(rows, tableHints, host, depth, { measure: undefined, toView }),
  });
}

function listParts(
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
  declared: number | undefined,
): Omit<ListParts, "table"> {
  return {
    declaredTotal: declared,
    drillField: hints?.drilldown?.field,
    record: (row) => renderRecord(row, undefined, host, depth + 1),
    drill: (row) => drillLoader(row, hints, host),
    ask: host.ask,
  };
}

// ---------------------------------------------------------------------------
// Table view
// ---------------------------------------------------------------------------

function unionKeys(rows: Row[]): string[] {
  return [...new Set(rows.flatMap((row) => Object.keys(row)))];
}

function pickColumns(
  rows: Row[],
  hints: UiHints | undefined,
): { columns: string[]; hidden: string[]; primary: string | undefined } {
  const keys = unionKeys(rows);
  // Hinted columns describe the manifest's own filter. A caller can pass a
  // different one, and then none of them may exist: fall back to the data.
  if (hints?.columns?.some((c) => keys.includes(c))) {
    return { columns: hints.columns, hidden: [], primary: pickPrimary(hints.columns, hints) };
  }
  const filled = keys.filter((k) => rows.some((row) => !isEmpty(row[k])));
  const primary = pickPrimary(filled, hints);
  if (filled.length === 0) return { columns: keys, hidden: [], primary };
  return {
    // {"type": "error"} is the point of a health check, so it goes up front.
    columns: orderKeys(filled, primary, (k) =>
      rows.some((row) => typeof row[k] === "string" && isShortProblem(k, row[k])),
    ),
    hidden: keys.filter((k) => !filled.includes(k)),
    primary,
  };
}

function isShortProblem(key: string, value: unknown): boolean {
  const tone = toneFor(key, value);
  return (tone === "bad" || tone === "warn") && String(value).length <= 24;
}

function rowId(row: Row): unknown {
  return row["id"] ?? row["Id"] ?? row["ID"];
}

const collator = new Intl.Collator(undefined, { numeric: true });

function compareValues(a: unknown, b: unknown): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return collator.compare(cellText(a), cellText(b));
}

function sortRows(rows: Row[], by: string, dir: "asc" | "desc" | undefined): Row[] {
  const sign = dir === "desc" ? -1 : 1;
  return [...rows].sort((a, b) => {
    // Empty cells stay last in both directions.
    const gap = Number(isEmpty(a[by])) - Number(isEmpty(b[by]));
    return gap !== 0 ? gap : compareValues(a[by], b[by]) * sign;
  });
}

function cellText(value: unknown): string {
  if (value === null || value === undefined) return "";
  return typeof value === "object" ? JSON.stringify(value) : String(value);
}

function renderTable(
  rows: Row[],
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
  grouped?: { measure: string | undefined; toView: HTMLElement },
): HTMLElement {
  const { columns: initial, hidden, primary } = pickColumns(rows, hints);
  const all = [...new Set([...initial, ...unionKeys(rows)])];
  let columns = initial;

  let sortBy = hints?.sort?.by && columns.includes(hints.sort.by) ? hints.sort.by : undefined;
  let sortDir: "asc" | "desc" = hints?.sort?.dir === "desc" ? "desc" : "asc";
  let filterText = "";
  let limit = PAGE_ROWS;
  /** What the filter searches, per row. Built on first use, dropped with the columns. */
  let searchable: Map<Row, string> | undefined;

  const root = el("div", "lc-table-view");
  const count = el("span", "lc-count");
  count.setAttribute("aria-live", "polite");
  const toolbar = el("div", "lc-toolbar");
  if (rows.length >= FILTER_MIN_ROWS) {
    const input = el("input", "lc-filter");
    input.type = "search";
    input.placeholder = "Filter…";
    input.setAttribute("aria-label", "Filter rows");
    input.addEventListener("input", () => {
      filterText = input.value.trim().toLowerCase();
      limit = PAGE_ROWS;
      renderRows();
    });
    toolbar.append(input, count);
  } else if (depth === 0) {
    toolbar.append(count);
  }
  if (toolbar.childElementCount > 0 && all.length >= PICKER_MIN_COLUMNS) toolbar.append(columnsButton());
  if (grouped) toolbar.append(grouped.toView);
  if (toolbar.childElementCount > 0) root.append(toolbar);

  const tbody = el("tbody");
  const headRow = el("tr");
  const headers = new Map<string, HTMLTableCellElement>();
  root.append(
    el(
      "div",
      depth === 0 ? "lc-table-wrap" : "lc-table-wrap lc-nested",
      el("table", "lc-table", el("thead", "", headRow), tbody),
    ),
  );
  const more = button("lc-btn lc-more", "", () => {
    const from = limit;
    limit += PAGE_ROWS;
    renderRows();
    // The button may be gone now, so the keyboard continues at the new rows.
    if (more.hidden) (tbody.children[from] as HTMLElement | undefined)?.focus();
  });
  root.append(more);
  if (hidden.length > 0) {
    root.append(
      el("p", "lc-empty-fields", `Empty in every row: ${hidden.map((k) => humanizeKey(k)).join(", ")}`),
    );
  }

  /** "Columns", with a checkbox per field that opens below the toolbar. */
  function columnsButton(): HTMLElement {
    const boxes = all.map((key) => {
      const box = el("input");
      box.type = "checkbox";
      box.checked = columns.includes(key);
      box.addEventListener("change", () => {
        const chosen = all.filter((_, i) => boxes[i]!.checked);
        columns = chosen;
        // An empty table would have no way to say what is missing.
        for (const b of boxes) b.disabled = b.checked && chosen.length === 1;
        if (sortBy !== undefined && !columns.includes(sortBy)) sortBy = undefined;
        searchable = undefined;
        renderHead();
        renderRows();
      });
      return box;
    });
    const picker = el(
      "div",
      "lc-picker",
      ...all.map((key, i) => el("label", "", boxes[i]!, labelled("span", key))),
    );
    picker.setAttribute("role", "group");
    picker.setAttribute("aria-label", "Columns to show");
    const toggle = button("lc-btn", "Columns", () => {
      const open = !picker.isConnected;
      toggle.setAttribute("aria-expanded", String(open));
      if (open) toolbar.after(picker);
      else picker.remove();
    });
    toggle.setAttribute("aria-expanded", "false");
    return toggle;
  }

  function renderHead(): void {
    headers.clear();
    for (const col of columns) {
      const filled = rows.map((r) => r[col]).filter((v) => !isEmpty(v));
      const numeric = filled.length > 0 && filled.every((v) => typeof v === "number");
      // Drop "_gb" from the heading only when every cell prints its own unit.
      const unitInCells = numeric && filled.every((v) => formatValue(col, v).unitInText);
      const sortButton = button("lc-sort", "", () => {
        sortDir = sortBy === col && sortDir === "asc" ? "desc" : "asc";
        sortBy = col;
        limit = PAGE_ROWS;
        renderRows();
      });
      sortButton.append(labelled("span", col, unitInCells), el("span", "lc-sort-arrow"));
      const th = el("th", numeric ? "lc-num" : "", sortButton);
      th.scope = "col";
      headers.set(col, th);
    }
    headRow.replaceChildren(...headers.values());
  }

  function searchText(row: Row): string {
    searchable ??= new Map();
    let text = searchable.get(row);
    if (text === undefined) {
      text = columns
        .map((col) => `${cellText(row[col])}\n${formatValue(col, row[col]).text}`)
        .join("\n")
        .toLowerCase();
      searchable.set(row, text);
    }
    return text;
  }

  function visibleRows(): Row[] {
    const shown = filterText ? rows.filter((row) => searchText(row).includes(filterText)) : rows;
    return sortBy === undefined ? shown : sortRows(shown, sortBy, sortDir);
  }

  function renderRows(): void {
    for (const [col, th] of headers) {
      const active = sortBy === col;
      th.querySelector(".lc-sort-arrow")!.textContent = active ? (sortDir === "asc" ? "▲" : "▼") : "";
      if (active) th.setAttribute("aria-sort", sortDir === "asc" ? "ascending" : "descending");
      else th.removeAttribute("aria-sort");
    }
    const visible = visibleRows();
    const total = rowCount(rows.length);
    count.textContent = visible.length === rows.length ? total : `${visible.length} of ${total}`;
    if (visible.length !== rows.length && grouped?.measure !== undefined) {
      const sum = measureText(grouped.measure, addUp(visible, grouped.measure));
      count.textContent += `, ${measureLabel(grouped.measure).toLowerCase()} ${sum}`;
    }
    tbody.replaceChildren(...visible.slice(0, limit).map(renderRow));
    more.hidden = visible.length <= limit;
    more.textContent = `Show ${Math.min(PAGE_ROWS, visible.length - limit)} more`;
  }

  function renderRow(row: Row): HTMLTableRowElement {
    const tr = el("tr");
    for (const col of columns) {
      const value = row[col];
      const td = el("td", typeof value === "number" ? "lc-num" : "");
      if (col === primary) td.classList.add("lc-primary");
      if (typeof value === "string" && value.length > WRAP_CHARS && /\s/.test(value)) {
        td.classList.add("lc-wrap");
      }
      td.append(
        hints?.badges?.[col] === "bool" && !isEmpty(value)
          ? renderPill(col, Boolean(value))
          : renderCell(col, value, host),
      );
      tr.append(td);
    }
    const load = detailLoader(row, hints, host, depth);
    if (load) makeExpandable(tr, columns.length, load);
    return tr;
  }

  renderHead();
  renderRows();
  return root;
}

/** Loads the drilldown tool's result for a row, when the manifest names one. */
function drillLoader(
  row: Row,
  hints: UiHints | undefined,
  host: RenderHost,
): (() => Promise<HTMLElement>) | undefined {
  const drilldown = hints?.drilldown;
  if (typeof drilldown?.tool !== "string") return undefined;
  const value = drilldown.field ? row[drilldown.field] : rowId(row);
  if (isEmpty(value) || typeof value === "object") return undefined;
  return async () => {
    // Tool arguments are declared as strings, whatever type the field has.
    const outcome = await host.callTool(drilldown.tool, { [drilldown.arg]: String(value) });
    if (!outcome.ok) {
      console.error("anyctl view: loading a row's details failed:", outcome.errorMessage);
      throw new Error("The details couldn't be loaded.");
    }
    return renderBody(outcome.value, undefined, host);
  };
}

/**
 * What opening a table row shows: the drilldown tool's result when there is
 * one, else the row itself when a cell had to be shortened.
 */
function detailLoader(
  row: Row,
  hints: UiHints | undefined,
  host: RenderHost,
  depth: number,
): (() => Promise<HTMLElement>) | undefined {
  const drill = drillLoader(row, hints, host);
  if (drill) return drill;
  if (Object.values(row).some(isShortened)) {
    return async () => renderRecord(row, undefined, host, depth + 1);
  }
  return undefined;
}

function isShortened(value: unknown): boolean {
  if (typeof value === "string") return value.length > CLAMP_CHARS;
  return !isInlineValue(value) || (Array.isArray(value) && value.length > MAX_CELL_CHIPS);
}

function makeExpandable(tr: HTMLTableRowElement, colSpan: number, load: () => Promise<HTMLElement>): void {
  let detail: HTMLTableRowElement | undefined;

  const toggle = (): void => {
    if (detail) {
      detail.remove();
      detail = undefined;
    } else {
      const cell = el("td", "lc-detail-cell", el("div", "lc-muted", "Loading…"));
      cell.colSpan = colSpan;
      detail = el("tr", "", cell);
      tr.after(detail);
      load().then(
        (content) => cell.replaceChildren(content),
        (err: unknown) =>
          cell.replaceChildren(
            el("div", "lc-tone-bad", err instanceof Error ? err.message : String(err)),
          ),
      );
    }
    tr.classList.toggle("lc-row-expanded", detail !== undefined);
    tr.setAttribute("aria-expanded", String(detail !== undefined));
  };

  tr.classList.add("lc-row-clickable");
  tr.tabIndex = 0;
  tr.setAttribute("aria-expanded", "false");
  tr.addEventListener("click", (ev) => {
    // Links and "+N more" inside the row keep their own behaviour.
    if (!(ev.target instanceof Element && ev.target.closest("a, button"))) toggle();
  });
  tr.addEventListener("keydown", (ev) => {
    if (ev.target === tr && (ev.key === "Enter" || ev.key === " ")) {
      ev.preventDefault();
      toggle();
    }
  });
}

/** One table cell: like renderValue, but always a single line. */
function renderCell(key: string, value: unknown, host: RenderHost): Node {
  if (isEmpty(value)) return el("span", "lc-muted", "–");
  if (isScalarList(value)) return renderChips(key, value, MAX_CELL_CHIPS);
  if (Array.isArray(value)) return el("span", "lc-muted", `${value.length} items`);
  if (isPlainObject(value)) {
    const text = Object.entries(value)
      .filter(([, v]) => !isEmpty(v) && typeof v !== "object")
      .map(([k, v]) => `${humanizeKey(k)}: ${formatValue(k, v).text}`)
      .join(" · ");
    return el("span", "lc-muted", text || `${Object.keys(value).length} fields`);
  }
  const node = renderValue(key, value, host);
  // The cell cuts long text off, so the tooltip has to carry all of it.
  if (node instanceof HTMLElement && !node.title) node.title = node.textContent ?? "";
  return node;
}

// ---------------------------------------------------------------------------
// Values
// ---------------------------------------------------------------------------

function renderValue(key: string, value: unknown, host: RenderHost): HTMLElement {
  if (isScalarList(value)) return renderScalarList(key, value, host);

  const { text, title, href } = formatValue(key, value);
  if (href !== undefined) return renderLink(href, host);

  const tone = toneFor(key, value);
  // Short statuses are pills; an error message is a sentence, so just coloured.
  if (tone !== undefined && (typeof value === "boolean" || text.length <= 24)) {
    return renderPill(key, value);
  }
  const span = el("span", tone ? `lc-tone-${tone}` : "", text);
  if (isIdLikeKey(key)) span.classList.add("lc-mono");
  if (title !== undefined) span.title = title;
  return span;
}

function renderPill(key: string, value: unknown): HTMLElement {
  const tone: Tone = toneFor(key, value) ?? "neutral";
  const pill = el("span", `lc-pill lc-pill-${tone}`, formatValue(key, value).text);
  if (value === false && tone === "neutral") pill.classList.add("lc-pill-off");
  return pill;
}

function renderLink(url: string, host: RenderHost): HTMLElement {
  const a = el("a", "lc-link", url.replace(/^https?:\/\//i, ""));
  a.href = url;
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  a.title = url;
  const open = host.openLink;
  if (open) {
    a.addEventListener("click", (ev) => {
      ev.preventDefault();
      open(url);
    });
  }
  return a;
}

/** Short values as chips, long ones (log lines, paths) one per line. */
function renderScalarList(key: string, values: unknown[], host: RenderHost): HTMLElement {
  if (values.some((v) => typeof v === "string" && v.length > 48)) {
    return el("ul", "lc-lines", ...values.map((v) => el("li", "", renderValue("", v, host))));
  }
  return renderChips(key, values, MAX_CHIPS, true);
}

function renderChips(key: string, values: unknown[], max: number, expandable = false): HTMLElement {
  const chip = (v: unknown): HTMLElement => el("span", "lc-chip", formatValue(key, v).text || "–");
  const wrap = el("span", "lc-chips", ...values.slice(0, max).map(chip));
  const rest = values.slice(max);
  if (rest.length === 0) return wrap;
  if (expandable) {
    const more = button("lc-btn", `+${rest.length} more`, () => more.replaceWith(...rest.map(chip)));
    wrap.append(more);
  } else {
    wrap.append(el("span", "lc-muted", `+${rest.length}`));
    wrap.title = values.map(cellText).join(", ");
  }
  return wrap;
}

function renderText(text: string): HTMLElement {
  return el("pre", "lc-panel lc-text", text);
}

function renderEmptyState(message: string): HTMLElement {
  return el("div", "lc-empty", message);
}

// ---------------------------------------------------------------------------
// JSON tree
// ---------------------------------------------------------------------------

function renderTree(value: unknown): HTMLElement {
  return el("div", "lc-panel lc-json", buildJsonNode(value, 0));
}

function buildJsonNode(value: unknown, depth: number): HTMLElement {
  if (typeof value === "object" && value !== null) {
    const isArray = Array.isArray(value);
    const entries = Object.entries(value);
    if (entries.length === 0) return el("span", "", isArray ? "[]" : "{}");
    const details = el(
      "details",
      "",
      el("summary", "", `${isArray ? "Array" : "Object"}(${entries.length})`),
      ...entries.map(([key, item]) =>
        el("div", "", el("span", "lc-json-key", `${key}: `), buildJsonNode(item, depth + 1)),
      ),
    );
    details.open = depth < 2;
    return details;
  }
  if (value === null || value === undefined) return el("span", "lc-json-null", "null");
  if (typeof value === "string") return el("span", "lc-json-string", JSON.stringify(value));
  return el("span", typeof value === "number" ? "lc-json-num" : "lc-json-bool", String(value));
}

/** False when the frame is known to be denied; browsers that can't say count as allowed. */
function mayUseClipboard(): boolean {
  const { featurePolicy } = document as Document & {
    featurePolicy?: { allowsFeature(name: string): boolean };
  };
  return navigator.clipboard !== undefined && featurePolicy?.allowsFeature("clipboard-write") !== false;
}

async function copyToClipboard(value: unknown, btn: HTMLButtonElement): Promise<void> {
  const original = btn.textContent;
  try {
    await navigator.clipboard.writeText(JSON.stringify(value, null, 2));
    btn.textContent = "Copied";
  } catch {
    // Not every browser says up front that the frame has no access.
    btn.textContent = "Copy failed";
  }
  btn.disabled = true;
  setTimeout(() => {
    btn.textContent = original;
    btn.disabled = false;
  }, 1500);
}
