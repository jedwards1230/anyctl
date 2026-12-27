/**
 * @file Pure rules behind the three layouts a manifest can ask for by name: a
 * picture grid, fill levels, and who is online. The manifest says which fields
 * mean what; nothing here knows a service. No DOM access, so `node --test` can
 * run it directly.
 */

import { formatValue, humanizeKey, isEmpty, lowerWords, toneFor } from "./format.ts";
import { rowProblem, type Row } from "./summary.ts";
import type { UiHints } from "./types.ts";

export type Layout = "grid" | "capacity" | "presence";

const DEFAULT_WARN_ABOVE = 80;

/**
 * The hinted layout, if these rows have the fields it is made of. A caller can
 * pass its own filter, and then the rows' shape decides as usual.
 */
export function layoutFor(rows: Row[], hints: UiHints | undefined): Layout | undefined {
  const { view, image, online } = hints ?? {};
  if (view === "grid" && image && rows.some((row) => image in row)) return view;
  if (view === "capacity" && rows.some((row) => levelOf(row, hints!))) return view;
  if (view === "presence" && online && rows.some((row) => isOn(row[online]) !== undefined)) return view;
  return undefined;
}

// ---------------------------------------------------------------------------
// Grid
// ---------------------------------------------------------------------------

/**
 * A picture's address, if the manifest allows its host. The address comes from
 * the service, so anything but plain https to a listed host is refused.
 */
export function imageUrl(value: unknown, hosts: string[] | undefined): string | undefined {
  const url = httpsUrl(value);
  return url && Array.isArray(hosts) && hosts.includes(url.host) ? url.href : undefined;
}

/** Hosts the pictures point to that the manifest doesn't list. */
export function unlistedHosts(rows: Row[], key: string, hosts: string[] | undefined): string[] {
  const found = rows.map((row) => httpsUrl(row[key])?.host).filter((h) => h !== undefined);
  return [...new Set(found)].filter((host) => !hosts?.includes(host));
}

function httpsUrl(value: unknown): URL | undefined {
  if (typeof value !== "string" || !URL.canParse(value)) return undefined;
  const url = new URL(value);
  return url.protocol === "https:" && !url.username && !url.password ? url : undefined;
}

export interface Lack {
  /** On one row: "no file", "not monitored". */
  text: string;
  /** After a count: "2 with no file", "2 not monitored". */
  counted: string;
}

/** How to say that a field is false or empty: "has_file" -> "no file". */
export function lackOf(key: string, rows: Row[]): Lack {
  const words = lowerWords(key);
  const label = humanizeKey(key, true).split(" ");
  if (words.some((w) => w === "no" || w === "not" || w === "without")) {
    return { text: `${label.join(" ")}: No`, counted: `with ${label.join(" ")}: No` };
  }
  const prefixed = label.length > 1 && (words[0] === "has" || words[0] === "is");
  const name = prefixed ? label.slice(1).join(" ") : lowerFirst(label.join(" "));
  const isFlag = rows.some((row) => typeof row[key] === "boolean");
  if (isFlag && words[0] !== "has") return { text: `not ${name}`, counted: `not ${name}` };
  return { text: `no ${name}`, counted: `with no ${name}` };
}

export function lacks(row: Row, key: string | undefined): boolean {
  return key !== undefined && (isEmpty(row[key]) || row[key] === false || row[key] === 0);
}

// ---------------------------------------------------------------------------
// Capacity
// ---------------------------------------------------------------------------

export interface Level {
  percent: number;
  /** The whole and what is left, printed with their units. */
  total: string;
  free: string;
  nearlyFull: boolean;
}

/** How full a row is, or undefined when its numbers are missing or impossible. */
export function levelOf(row: Row, hints: UiHints): Level | undefined {
  const { total: totalKey, free: freeKey, used: usedKey } = hints;
  const partKey = freeKey ?? usedKey;
  if (!totalKey || !partKey) return undefined;
  const total = row[totalKey];
  const part = row[partKey];
  if (!isAmount(total) || !isAmount(part) || total === 0) return undefined;
  const free = freeKey ? part : Math.max(0, total - part);
  // More free than there is can't be right; more used can (a quota overrun).
  if (free > total) return undefined;
  const percent = ((freeKey ? total - part : part) / total) * 100;
  return {
    percent,
    total: formatValue(totalKey, total).text,
    free: formatValue(partKey, free).text,
    nearlyFull: percent > (hints.warn_above ?? DEFAULT_WARN_ABOVE),
  };
}

function isAmount(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0;
}

/** Rounded, but never to a "100%" with room left or a "0%" with something in it. */
export function percentText(percent: number): string {
  if (percent > 0 && percent < 1) return "Under 1%";
  if (percent > 99 && percent < 100) return "99%";
  return `${Math.round(percent)}%`;
}

/** What to look at: a problem, then a row that is nearly full, then the fullest. */
export function byUrgency(rows: Row[], hints: UiHints): Row[] {
  const rank = (row: Row): number => {
    if (rowProblem(row)) return 0;
    return levelOf(row, hints)?.nearlyFull ? 1 : 2;
  };
  const percent = (row: Row): number => levelOf(row, hints)?.percent ?? -1;
  return [...rows].sort((a, b) => rank(a) - rank(b) || percent(b) - percent(a));
}

/** "fast needs a look, backup is nearly full", or that there is room. */
export function capacityHeadline(rows: Row[], hints: UiHints, nameOf: (row: Row) => string): string {
  const levels = rows.map((row) => ({ row, level: levelOf(row, hints) }));
  const names = (picked: { row: Row }[]): string[] => picked.map(({ row }) => nameOf(row));
  const full = levels.filter(({ level }) => level !== undefined && level.percent >= 100);
  const nearly = levels.filter(({ level }) => level?.nearlyFull && level.percent < 100);
  const clauses = [
    clause(names(levels.filter(({ row }) => rowProblem(row))), "needs a look", "need a look"),
    clause(names(full), "is full", "are full"),
    clause(names(nearly), "is nearly full", "are nearly full"),
  ].filter((c) => c !== undefined);
  if (clauses.length > 0) return clauses.join(", ");
  const known = levels.filter(({ level }) => level !== undefined);
  if (known.length < rows.length) return `${known.length} of ${rows.length} have room`;
  return rows.length === 1 ? `${nameOf(rows[0]!)} has room` : `All ${rows.length} have room`;
}

function clause(names: string[], one: string, many: string): string | undefined {
  if (names.length === 0) return undefined;
  if (names.length === 1) return `${names[0]} ${one}`;
  return `${names.length === 2 ? names.join(" and ") : names.length} ${many}`;
}

// ---------------------------------------------------------------------------
// Presence
// ---------------------------------------------------------------------------

/** true, false, or undefined when the row doesn't say. */
export function isOn(value: unknown): boolean | undefined {
  if (typeof value === "boolean") return value;
  if (value === 1 || value === 0) return value === 1;
  if (typeof value !== "string" || value.trim() === "") return undefined;
  const word = value.trim().toLowerCase();
  if (word === "true" || word === "false") return word === "true";
  // Read it as a status word, whatever the field is called.
  return toneFor("status", word) === "good";
}

/** "online" and "offline", or "connected" and "not connected" for that flag. */
export function presenceWords(key: string, rows: Row[]): { on: string; off: string } {
  const words = lowerWords(key);
  const isFlag = rows.some((row) => typeof row[key] === "boolean");
  if (!isFlag || words.at(-1) === "online") return { on: "online", off: "offline" };
  const label = humanizeKey(key).split(" ");
  const name =
    words[0] === "is" && label.length > 1 ? label.slice(1).join(" ") : lowerFirst(label.join(" "));
  return { on: name, off: `not ${name}` };
}

export function presenceHeadline(states: (boolean | undefined)[], words: { on: string; off: string }): string {
  const count = (state: boolean | undefined): number => states.filter((s) => s === state).length;
  const unknown = count(undefined);
  const text = `${count(true)} ${words.on}, ${count(false)} ${words.off}`;
  return unknown > 0 ? `${text}, ${unknown} unknown` : text;
}

/** Leaves "DNS name" alone. */
function lowerFirst(text: string): string {
  return /^[A-Z][A-Z]/.test(text) ? text : text.charAt(0).toLowerCase() + text.slice(1);
}
