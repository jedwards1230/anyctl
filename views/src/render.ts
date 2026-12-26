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

import {
  findProblems,
  formatValue,
  guessPrimary,
  humanizeKey,
  isEmpty,
  isIdLikeKey,
  isPlainObject,
  orderKeys,
  toneFor,
  type Problem,
  type Tone,
} from "./format";
import type { Drilldown, UiHints } from "./types";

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

type Row = Record<string, unknown>;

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
    const formatted = renderBody(result, hints ?? undefined, host);
    container.replaceChildren(
      el("div", "lc-view", renderHeader(result, title, formatted), formatted),
    );
  } catch (err) {
    renderErrorState(container, err);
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

export function renderErrorState(container: HTMLElement, err: unknown): void {
  container.replaceChildren(
    el(
      "div",
      "lc-error",
      el("div", "", "Couldn't render this result."),
      el("pre", "", err instanceof Error ? err.message : String(err)),
    ),
  );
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
  const copy = button("lc-btn", "Copy", () => void copyToClipboard(result, copy));
  copy.title = "Copy the result as JSON";
  actions.append(copy);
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
  if (hints?.view === "tree") return renderTree(result);
  if (hints?.view === "table" && Array.isArray(result)) {
    const rows = result.filter(isPlainObject);
    if (rows.length > 0) return renderTable(rows, hints, host, 0);
  }
  // Any other hint names a layout this shape can't take; the shape wins.

  if (Array.isArray(result) && result.length === 0) return renderEmptyState("No results.");
  if (isRowList(result)) return renderTable(result, hints, host, 0);
  if (isScalarList(result)) return renderScalarList("", result, host);
  if (isPlainObject(result)) return renderRootRecord(result, hints, host);
  if (typeof result === "string") return renderText(result);
  if (typeof result === "object") return renderTree(result);
  return el("div", "lc-scalar", formatValue("", result).text);
}

function renderRootRecord(obj: Row, hints: UiHints | undefined, host: RenderHost): HTMLElement {
  if (Object.values(obj).every(isEmpty)) return renderRecord(obj, hints, host, 0);

  const wrap = el("div", "lc-root");
  const problems = findProblems(obj);
  // In a short flat record the red field is already in plain sight.
  if (Object.keys(obj).length > FILTER_MIN_ROWS || problems.some((p) => p.path.length > 1)) {
    if (problems.length > 0) wrap.append(renderProblems(problems));
  }
  wrap.append(renderRecord(obj, hints, host, 0));
  return wrap;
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
  const present = Object.keys(obj).filter((k) => !isEmpty(obj[k]));
  const empty = Object.keys(obj).filter((k) => isEmpty(obj[k]));
  const primary = pickPrimary(present, hints);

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
    const body = renderNested(key, value, host, depth + 1);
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

function renderNested(key: string, value: unknown, host: RenderHost, depth: number): HTMLElement {
  if (depth > MAX_SECTION_DEPTH) return renderTree(value);
  if (isRowList(value)) return renderTable(value, undefined, host, depth);
  if (isPlainObject(value)) return renderRecord(value, undefined, host, depth);
  if (isScalarList(value)) return renderScalarList(key, value, host);
  return renderTree(value);
}

function pickPrimary(keys: string[], hints: UiHints | undefined): string | undefined {
  return hints?.primary && keys.includes(hints.primary) ? hints.primary : guessPrimary(keys);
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

function compareValues(a: unknown, b: unknown): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return cellText(a).localeCompare(cellText(b), undefined, { numeric: true });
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
): HTMLElement {
  const { columns, hidden, primary } = pickColumns(rows, hints);
  const drilldown = typeof hints?.drilldown?.tool === "string" ? hints.drilldown : undefined;

  let sortBy = hints?.sort?.by && columns.includes(hints.sort.by) ? hints.sort.by : undefined;
  let sortDir: "asc" | "desc" = hints?.sort?.dir === "desc" ? "desc" : "asc";
  let filterText = "";

  const root = el("div", "lc-table-view");
  const count = el("span", "lc-count");
  count.setAttribute("aria-live", "polite");
  if (rows.length >= FILTER_MIN_ROWS) {
    const input = el("input", "lc-filter");
    input.type = "search";
    input.placeholder = "Filter…";
    input.setAttribute("aria-label", "Filter rows");
    input.addEventListener("input", () => {
      filterText = input.value.trim().toLowerCase();
      renderRows();
    });
    root.append(el("div", "lc-toolbar", input, count));
  } else if (depth === 0) {
    root.append(el("div", "lc-toolbar", count));
  }

  const tbody = el("tbody");
  const headRow = el("tr");
  const headers = new Map<string, HTMLTableCellElement>();
  for (const col of columns) {
    const filled = rows.map((r) => r[col]).filter((v) => !isEmpty(v));
    const numeric = filled.length > 0 && filled.every((v) => typeof v === "number");
    // Drop "_gb" from the heading only when every cell prints its own unit.
    const unitInCells = numeric && filled.every((v) => formatValue(col, v).unitInText);
    const sortButton = button("lc-sort", "", () => {
      sortDir = sortBy === col && sortDir === "asc" ? "desc" : "asc";
      sortBy = col;
      renderRows();
    });
    sortButton.append(labelled("span", col, unitInCells), el("span", "lc-sort-arrow"));
    const th = el("th", numeric ? "lc-num" : "", sortButton);
    th.scope = "col";
    headers.set(col, th);
    headRow.append(th);
  }
  const wrap = el(
    "div",
    depth === 0 ? "lc-table-wrap" : "lc-table-wrap lc-nested",
    el("table", "lc-table", el("thead", "", headRow), tbody),
  );
  root.append(wrap);
  if (hidden.length > 0) {
    root.append(
      el("p", "lc-empty-fields", `Empty in every row: ${hidden.map((k) => humanizeKey(k)).join(", ")}`),
    );
  }

  function visibleRows(): Row[] {
    const shown = filterText
      ? rows.filter((row) =>
          columns.some((col) =>
            `${cellText(row[col])}\n${formatValue(col, row[col]).text}`.toLowerCase().includes(filterText),
          ),
        )
      : rows;
    if (sortBy === undefined) return shown;
    const col = sortBy;
    const dir = sortDir === "desc" ? -1 : 1;
    return [...shown].sort((a, b) => {
      // Empty cells stay last in both directions.
      const gap = Number(isEmpty(a[col])) - Number(isEmpty(b[col]));
      return gap !== 0 ? gap : compareValues(a[col], b[col]) * dir;
    });
  }

  function renderRows(): void {
    for (const [col, th] of headers) {
      const active = sortBy === col;
      th.querySelector(".lc-sort-arrow")!.textContent = active ? (sortDir === "asc" ? "▲" : "▼") : "";
      if (active) th.setAttribute("aria-sort", sortDir === "asc" ? "ascending" : "descending");
      else th.removeAttribute("aria-sort");
    }
    const visible = visibleRows();
    const total = `${rows.length} row${rows.length === 1 ? "" : "s"}`;
    count.textContent = visible.length === rows.length ? total : `${visible.length} of ${total}`;
    tbody.replaceChildren(...visible.map(renderRow));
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
    const load = detailLoader(row, drilldown, host, depth);
    if (load) makeExpandable(tr, columns.length, load);
    return tr;
  }

  renderRows();
  return root;
}

/**
 * What opening a row shows: the drilldown tool's result when the manifest
 * names one, else the row itself when a cell had to be shortened.
 */
function detailLoader(
  row: Row,
  drilldown: Drilldown | undefined,
  host: RenderHost,
  depth: number,
): (() => Promise<HTMLElement>) | undefined {
  const id = rowId(row);
  if (drilldown && !isEmpty(id)) {
    return async () => {
      // Tool arguments are declared as strings, whatever type the id has.
      const outcome = await host.callTool(drilldown.tool, { [drilldown.arg]: String(id) });
      if (!outcome.ok) throw new Error(outcome.errorMessage ?? "Drilldown failed.");
      return renderBody(outcome.value, undefined, host);
    };
  }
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

async function copyToClipboard(value: unknown, btn: HTMLButtonElement): Promise<void> {
  const original = btn.textContent;
  try {
    await navigator.clipboard.writeText(JSON.stringify(value, null, 2));
    btn.textContent = "Copied";
  } catch {
    // Some hosts don't grant the frame clipboard access.
    btn.textContent = "Copy failed";
  }
  btn.disabled = true;
  setTimeout(() => {
    btn.textContent = original;
    btn.disabled = false;
  }, 1500);
}

// ---------------------------------------------------------------------------
// DOM helpers
// ---------------------------------------------------------------------------

/** Create an element. Strings become text nodes, so result data is never HTML. */
function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  className = "",
  ...children: (Node | string)[]
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (className) node.className = className;
  node.append(...children);
  return node;
}

function button(className: string, label: string, onClick: () => void): HTMLButtonElement {
  const btn = el("button", className, label);
  btn.type = "button";
  btn.addEventListener("click", onClick);
  return btn;
}

/** A readable field label that keeps the original key in its tooltip. */
function labelled<K extends "dt" | "h2" | "span">(
  tag: K,
  key: string,
  dropUnit = false,
): HTMLElementTagNameMap[K] {
  const node = el(tag, "", humanizeKey(key, dropUnit));
  node.title = key;
  return node;
}
