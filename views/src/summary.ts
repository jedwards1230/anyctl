/**
 * @file Pure analysis behind the grouped view of a list: which fields can group
 * the rows, which can be added up, and which of them to start with.
 *
 * Like format.ts, it decides from field names and values alone, never from the
 * service, and has no DOM access so `node --test` can run it directly. A
 * manifest's `ui.summary` hint overrides the choice, not the arithmetic.
 */

import {
  formatValue,
  guessPrimary,
  hasQuantityUnit,
  humanizeKey,
  isEmpty,
  isErrorText,
  isIdentifierNumber,
  isIdLikeKey,
  isPlainObject,
  lowerWords,
  timeOf,
  toneFor,
} from "./format.ts";
import type { UiHints } from "./types.ts";

export type Row = Record<string, unknown>;

export interface Summary {
  /** Fields that split the rows into a readable number of groups. */
  categories: string[];
  /** Numeric fields that can be added up, the most likely one first. */
  measures: string[];
  /** The field that says when a row happened. */
  time: string | undefined;
  /** What to start with; no `sum` means counting rows. */
  by: string;
  sum: string | undefined;
  /** Whether the list should open grouped rather than as a table. */
  open: boolean;
}

export interface Group {
  label: string;
  rows: Row[];
  total: number;
}

/** Fewer rows than this are read, not summarized. */
const MIN_ROWS = 6;
/** A list opens grouped only when it is too long to take in at a glance. */
const MIN_ROWS_TO_OPEN = 12;
const MAX_GROUPS = 50;
/** The starting group field should fit on one screen. */
const IDEAL_GROUPS = 12;
const MAX_LABEL_CHARS = 40;

const MONEY_WORDS = new Set(["amount", "cost", "costs", "fee", "revenue", "spend", "spent"]);
const TOTAL_WORDS = new Set(["count", "sum", "total"]);
const QUANTITY_WORDS = new Set([
  "bytes", "downloads", "duration", "errors", "hits", "qty", "quantity", "requests", "size",
  "tokens", "usage", "used", "views",
]);
/** One of these anywhere in the name makes adding up meaningless. */
const NEVER_ADDED = new Set([
  "average", "avg", "latitude", "limit", "longitude", "max", "mean", "median", "min", "pct",
  "percent", "percentile", "price", "rate", "rating", "ratio", "score", "temp", "temperature",
  "threshold",
]);
/** These name a position or a setting when they come last. */
const NEVER_ADDED_LAST = new Set([
  "episode", "lat", "level", "lng", "lon", "offset", "order", "page", "position", "priority",
  "rank", "season",
]);

/** How sure we are that a numeric field can be added up; undefined = it can't. */
function measureRank(key: string): number | undefined {
  const words = lowerWords(key);
  const last = words.at(-1) ?? "";
  if (isIdLikeKey(key) || isIdentifierNumber(key) || NEVER_ADDED_LAST.has(last)) return undefined;
  if (words.some((w) => NEVER_ADDED.has(w) || /^p\d\d$/.test(w))) return undefined;
  if (words.some((w) => MONEY_WORDS.has(w))) return 0;
  if (words.some((w) => TOTAL_WORDS.has(w))) return 1;
  if (words.some((w) => QUANTITY_WORDS.has(w)) || hasQuantityUnit(key)) return 2;
  return 3;
}

/** Everything one pass over a column can tell. */
interface Column {
  filled: number;
  distinct: number;
  numeric: boolean;
  time: boolean;
  groupable: boolean;
  /** Equal for two fields that split the rows the same way. */
  split: string;
}

function readColumn(rows: Row[], key: string): Column {
  const seen = new Map<unknown, number>();
  const order: number[] = [];
  let filled = 0;
  let numeric = true;
  let time = true;
  let short = true;
  for (const row of rows) {
    const raw = row[key];
    const value = isEmpty(raw) ? undefined : raw;
    let index = seen.get(value);
    if (index === undefined) seen.set(value, (index = seen.size));
    order.push(index);
    if (value === undefined) continue;
    filled++;
    numeric &&= typeof value === "number";
    time &&= timeOf(key, value) !== undefined;
    short &&=
      typeof value === "boolean" ||
      (typeof value === "string" && value.length <= MAX_LABEL_CHARS) ||
      (typeof value === "number" && isIdentifierNumber(key));
  }
  const distinct = seen.size;
  return {
    filled,
    distinct,
    numeric: numeric && filled > 0,
    time: time && filled > 0,
    groupable:
      short &&
      filled * 2 >= rows.length &&
      distinct >= 2 &&
      distinct <= MAX_GROUPS &&
      distinct * 2 <= rows.length,
    split: distinct <= MAX_GROUPS ? order.join() : key,
  };
}

/**
 * How a list can be grouped, or undefined when no field splits it into groups
 * worth showing.
 */
export function summarize(rows: Row[], hints?: UiHints): Summary | undefined {
  const hinted = hints?.summary;
  if (rows.length < (hinted ? 2 : MIN_ROWS)) return undefined;

  const keys = [...new Set(rows.flatMap((row) => Object.keys(row)))];
  const columns = new Map(keys.map((key) => [key, readColumn(rows, key)]));
  const col = (key: string): Column => columns.get(key)!;

  const by = usableGroup(rows, hinted?.by) ? hinted?.by : undefined;
  const sum = hinted?.sum !== undefined && columns.get(hinted.sum)?.numeric ? hinted.sum : undefined;

  // Two fields that split the rows the same way ("model", "model_group") are
  // one choice, not two. The hinted one keeps its place.
  const splits = new Set<string>(by === undefined ? [] : [col(by).split]);
  const categories = keys.filter((key) => {
    if (key === by) return true;
    const c = col(key);
    if (!c.groupable || c.time || isIdLikeKey(key) || isErrorText(lowerWords(key))) return false;
    if (splits.has(c.split)) return false;
    splits.add(c.split);
    return true;
  });
  if (categories.length === 0) return undefined;

  const ranks = new Map<string, number>();
  for (const key of keys) {
    const c = col(key);
    const rank = key === sum ? -1 : measureRank(key);
    if (!c.numeric || c.time || rank === undefined || c.filled * 2 < rows.length) continue;
    if (key !== sum && !rows.some((row) => row[key] !== 0 && !isEmpty(row[key]))) continue;
    ranks.set(key, rank);
  }
  if (sum !== undefined) ranks.set(sum, -1);
  const measures = [...ranks.keys()].sort((a, b) => ranks.get(a)! - ranks.get(b)!);
  const first = measures[0];
  // Adding up a number we don't recognise is an offer, not a headline.
  const obvious = first !== undefined && ranks.get(first)! < 3 ? first : undefined;

  const primary = guessPrimary(keys);
  // Rows that each carry their own name are things to look up, so their list
  // opens as a table. Rows that repeat names are events, best seen added up.
  const named = primary !== undefined && col(primary).distinct >= col(primary).filled * 0.9;
  // Hints that shape a table were written for the table.
  const tableHints = Boolean(hints?.view || hints?.columns || hints?.sort);

  return {
    categories,
    measures,
    time: keys.find((key) => col(key).time && col(key).filled * 2 >= rows.length),
    by: by ?? mostTelling(categories, (key) => col(key).distinct),
    sum: sum ?? obvious,
    open:
      hinted !== undefined ||
      (rows.length >= MIN_ROWS_TO_OPEN && obvious !== undefined && !named && !tableHints),
  };
}

function usableGroup(rows: Row[], key: string | undefined): boolean {
  if (key === undefined) return false;
  const values = rows.map((row) => row[key]).filter((v) => !isEmpty(v));
  return values.length > 0 && values.every((v) => typeof v !== "object");
}

/** The field with the most groups that still fit on one screen. */
function mostTelling(categories: string[], distinct: (key: string) => number): string {
  const fits = categories.filter((key) => distinct(key) <= IDEAL_GROUPS);
  if (fits.length > 0) return fits.reduce((a, b) => (distinct(b) > distinct(a) ? b : a));
  return categories.reduce((a, b) => (distinct(b) < distinct(a) ? b : a));
}

/** Split rows by one field, largest total first. Counts rows without `sum`. */
export function groupRows(rows: Row[], by: string, sum: string | undefined): Group[] {
  const groups = new Map<unknown, Row[]>();
  for (const row of rows) {
    const value = isEmpty(row[by]) ? undefined : row[by];
    const group = groups.get(value);
    if (group) group.push(row);
    else groups.set(value, [row]);
  }
  return [...groups]
    .map(([value, members]) => ({
      label: value === undefined ? "None" : formatValue(by, value).text,
      rows: members,
      total: addUp(members, sum),
    }))
    .sort((a, b) => b.total - a.total || b.rows.length - a.rows.length || a.label.localeCompare(b.label));
}

export function addUp(rows: Row[], sum: string | undefined): number {
  if (sum === undefined) return rows.length;
  let total = 0;
  for (const row of rows) {
    const value = row[sum];
    if (typeof value === "number" && Number.isFinite(value)) total += value;
  }
  // 0.1 + 0.2 - 0.3 is not zero until the float noise is gone.
  return Number(total.toFixed(12));
}

/** "Spend" for spend, "Duration" for duration_ms: its totals print the unit. */
export function measureLabel(sum: string | undefined): string {
  if (sum === undefined) return "Row count";
  return humanizeKey(sum, formatValue(sum, 1).unitInText === true);
}

export function measureText(sum: string | undefined, total: number): string {
  return formatValue(sum ?? "count", total).text;
}

export function rowCount(n: number): string {
  return `${measureText(undefined, n)} row${n === 1 ? "" : "s"}`;
}

/** The first field that marks a row as failed, or as worth a look. */
export function rowProblem(row: Row): { key: string; value: unknown } | undefined {
  let warning: { key: string; value: unknown } | undefined;
  for (const [key, value] of Object.entries(row)) {
    const tone = toneFor(key, value);
    if (tone === "bad") return { key, value };
    if (tone === "warn") warning ??= { key, value };
  }
  return warning;
}

/** "5 with status failure", or "5 need attention" when they differ. */
export function describeProblems(rows: Row[]): string | undefined {
  const problems = rows.map(rowProblem).filter((p) => p !== undefined);
  const first = problems[0];
  if (first === undefined) return undefined;
  const same =
    typeof first.value === "string" &&
    first.value.length <= MAX_LABEL_CHARS &&
    problems.every((p) => p.key === first.key && p.value === first.value);
  return same
    ? `${problems.length} with ${humanizeKey(first.key).toLowerCase()} ${String(first.value)}`
    : `${problems.length} need${problems.length === 1 ? "s" : ""} attention`;
}

const TOTAL_KEY = /^(?:total|count|total_?(?:count|rows|items|records|results|hits|entries|elements)|(?:row|item|record|result|hit)s?_?(?:total|count))$/i;

/**
 * How many rows exist according to the fields around a list, when that is more
 * than the list holds: totals then cover one page, and have to say so.
 */
export function declaredTotal(envelope: Row, rows: Row[]): number | undefined {
  const totals = Object.entries(envelope)
    .filter(([key, value]) => TOTAL_KEY.test(key) && Number.isInteger(value))
    .map(([, value]) => value as number);
  const most = Math.max(0, ...totals);
  return most > rows.length ? most : undefined;
}

/**
 * Words that single out one row in a chat message. Values come from the
 * service, so they are quoted (which also escapes line breaks) and kept short.
 */
export function describeRow(rows: Row[], row: Row, preferred: (string | undefined)[]): string {
  const usable = (key: string): boolean => !isEmpty(row[key]) && typeof row[key] !== "object";
  const quote = (key: string): string =>
    `${key} is ${JSON.stringify(String(row[key]).slice(0, 80))}`;
  const keys = Object.keys(row).filter(usable);
  const candidates = [...preferred.filter((k) => k !== undefined), "id", ...keys.filter(isIdLikeKey)];
  const unique = candidates.find(
    (key) => usable(key) && new Set(rows.map((r) => r[key])).size === rows.length,
  );
  if (unique !== undefined) return quote(unique);
  return keys
    .filter((key) => String(row[key]).length <= MAX_LABEL_CHARS)
    .slice(0, 4)
    .map(quote)
    .join(" and ");
}

/**
 * The list a wrapper object is really about: its only list of objects, with
 * nothing but plain fields around it, as in {page, total, rows: [...]}.
 */
export function wrappedList(obj: Row): { key: string; rows: Row[]; rest: Row } | undefined {
  let found: { key: string; rows: Row[] } | undefined;
  for (const [key, value] of Object.entries(obj)) {
    if (typeof value !== "object" || value === null || isEmpty(value)) continue;
    if (found || !Array.isArray(value) || !value.every(isPlainObject)) return undefined;
    found = { key, rows: value };
  }
  if (!found) return undefined;
  const { [found.key]: _, ...rest } = obj;
  return { ...found, rest };
}
