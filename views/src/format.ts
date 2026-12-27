/**
 * @file Pure field heuristics for the result View: how to label a key, how to
 * print a value, and whether a value means "good" or "bad".
 *
 * Everything here decides from the key name and the value alone, never from
 * the service, so it applies to every manifest without configuration. The rule
 * throughout: when a field is not clearly recognised, leave it as it came.
 * No DOM access, so `node --test` can run it directly.
 */

export type Tone = "good" | "warn" | "bad" | "neutral";

export interface FormatContext {
  /** Current time in ms; injectable so tests and screenshots are stable. */
  now?: number;
  locale?: string;
}

export interface Formatted {
  text: string;
  /** Exact value for the tooltip, set only when `text` lost something. */
  title?: string;
  /** Set when the value is an http(s) URL. */
  href?: string;
  /** The unit moved from the key into the text ("uptime_seconds" -> "6d 2h"). */
  unitInText?: boolean;
}

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** null, undefined, "", [] and {}: nothing worth a row of its own. */
export function isEmpty(value: unknown): boolean {
  if (value === null || value === undefined || value === "") return true;
  if (Array.isArray(value)) return value.length === 0;
  return isPlainObject(value) && Object.keys(value).length === 0;
}

// ---------------------------------------------------------------------------
// Key names
// ---------------------------------------------------------------------------

const ACRONYMS = new Set([
  "acl", "api", "cpu", "db", "dns", "gpu", "http", "https", "id", "ip", "json", "mcp", "nfs",
  "os", "ram", "rpm", "sku", "sso", "ssh", "ssl", "tls", "tpm", "ttl", "ui", "uri", "url", "uuid", "vpn",
]);

/** A trailing size unit, as `size_gb`, `freeGiB` or `sizeBytes`. */
const SIZE_UNIT = /(?:^|_)(bytes)$|_([KMGT]i?B|[kmgt]i?b)$|(?<=[a-z0-9])(Bytes|[KMGT]i?B)$/;
const SECONDS_UNIT = /(?:_(?:seconds|secs|sec)|(?<=[a-z0-9])(?:Seconds|Secs|Sec))$/;
const MILLIS_UNIT = /(?:_(?:ms|millis|milliseconds)|(?<=[a-z0-9])(?:Ms|Millis|Milliseconds))$/;
const PERCENT_UNIT = /(?:_(?:percent|pct)|(?<=[a-z0-9])(?:Percent|Pct))$/;

/** Split snake_case / camelCase into words, keeping each word's case. */
function splitWords(key: string): string[] {
  return key
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1 $2")
    .split(/[_\s]+/)
    .filter(Boolean);
}

const wordCache = new Map<string, string[]>();

/** Cached: a table asks about the same few keys once per cell. */
export function lowerWords(key: string): string[] {
  let words = wordCache.get(key);
  if (words === undefined) {
    words = splitWords(key).map((w) => w.toLowerCase());
    wordCache.set(key, words);
  }
  return words;
}

/** Does the name end in a unit that can be added up (bytes, seconds)? */
export function hasQuantityUnit(key: string): boolean {
  return [SIZE_UNIT, SECONDS_UNIT, MILLIS_UNIT].some((unit) => unit.test(key));
}

/**
 * Human label for a field name: "mcp_protocol_version" -> "MCP protocol
 * version". Keys that look like data rather than identifiers (host names,
 * UUIDs, paths, hashes) are returned untouched.
 */
export function humanizeKey(key: string, dropUnit = false): string {
  if (!/^[A-Za-z][A-Za-z0-9_]*$/.test(key) || /^[0-9a-f]{12,}$/i.test(key)) return key;
  let base = key;
  if (dropUnit) {
    for (const unit of [SIZE_UNIT, SECONDS_UNIT, MILLIS_UNIT, PERCENT_UNIT]) {
      const stripped = key.replace(unit, "");
      if (stripped !== key && stripped !== "") {
        base = stripped;
        break;
      }
    }
  }
  const words = splitWords(base);
  if (words.length === 0) return key;
  return words
    .map((word, i) => {
      const lower = word.toLowerCase();
      if (ACRONYMS.has(lower)) return lower.toUpperCase();
      // An already upper-case word ("DNS", "ZFS") is an acronym we don't know.
      if (word.length > 1 && word === word.toUpperCase()) return word;
      return i === 0 ? lower.charAt(0).toUpperCase() + lower.slice(1) : lower;
    })
    .join(" ");
}

export function isIdLikeKey(key: string): boolean {
  const last = lowerWords(key).at(-1);
  return last === "id" || last === "uuid" || last === "guid";
}

/**
 * The fields worth reading in one record: all but its ids, which only mean
 * something to the service. A record of nothing but ids keeps them. The JSON
 * button still shows everything.
 */
export function readableKeys(row: Record<string, unknown>): string[] {
  const keys = Object.keys(row);
  const readable = keys.filter((k) => !isIdLikeKey(k) || (typeof row[k] === "object" && row[k] !== null));
  return readable.some((k) => !isEmpty(row[k])) ? readable : keys;
}

// ---------------------------------------------------------------------------
// Column / field order
// ---------------------------------------------------------------------------

const NAME_KEYS = ["name", "title", "display_name", "displayname", "hostname", "username"];

/** The field that names a row, or undefined when none is obvious. */
export function guessPrimary(keys: string[]): string | undefined {
  const byLower = new Map(keys.map((k) => [k.toLowerCase(), k]));
  for (const name of NAME_KEYS) {
    const hit = byLower.get(name);
    if (hit !== undefined) return hit;
  }
  // "user_alias", then "model_name".
  for (const word of ["alias", "name"]) {
    const hit = keys.find((k) => lowerWords(k).at(-1) === word);
    if (hit !== undefined) return hit;
  }
  return undefined;
}

/**
 * Default order: the naming field, then health, then the rest as they came,
 * then ids. The server sends object keys sorted alphabetically (Go maps), so
 * the incoming order carries no meaning worth preserving. `isSignal` marks
 * keys whose values turned out to be health data, whatever they are called.
 */
export function orderKeys(
  keys: string[],
  primary: string | undefined,
  isSignal: (key: string) => boolean = () => false,
): string[] {
  const rank = (key: string): number => {
    if (key === primary) return 0;
    if (isStatusKey(key) || isHealthFlag(key) || isSignal(key)) return 1;
    return isIdLikeKey(key) ? 3 : 2;
  };
  return [...keys].sort((a, b) => rank(a) - rank(b)); // Array#sort is stable.
}

// ---------------------------------------------------------------------------
// Good / bad
// ---------------------------------------------------------------------------

const STATUS_WORDS = new Set(["status", "state", "health", "phase", "severity", "conclusion"]);
/** Too common as plain fields ("type": "movie"), so only known-bad values count. */
const PROBLEM_ONLY_KEYS = new Set(["type", "level"]);

const GOOD_VALUES = new Set([
  "active", "alive", "available", "complete", "completed", "connected", "enabled", "healthy", "ok",
  "online", "pass", "passed", "ready", "reachable", "running", "success", "succeeded", "up",
]);
const WARN_VALUES = new Set(["degraded", "warn", "warning"]);
const BAD_VALUES = new Set([
  "critical", "crashed", "dead", "down", "error", "failed", "failure", "faulted", "offline",
  "unavailable", "unhealthy", "unreachable",
]);

/** false is a fault. */
const MUST_BE_TRUE = new Set(["accessible", "alive", "healthy", "ok", "reachable", "ready"]);
/** true is good; false is a normal state (a device that is switched off). */
const GOOD_WHEN_TRUE = new Set(["active", "available", "connected", "online", "running", "up"]);
/** true is a fault. */
const MUST_BE_FALSE = new Set([
  "degraded", "error", "errored", "failed", "faulted", "unhealthy", "unreachable",
]);
/** true deserves a look but may be deliberate. */
const WARN_WHEN_TRUE = new Set(["blocked", "expired"]);
const NO_ERROR_VALUES = new Set(["false", "n/a", "no error", "none", "null", "ok"]);
const ERROR_WORDS = new Set(["error", "errors", "failure"]);

function isStatusKey(key: string): boolean {
  return STATUS_WORDS.has(lowerWords(key).at(-1) ?? "");
}

function isHealthFlag(key: string): boolean {
  const last = lowerWords(key).at(-1) ?? "";
  return MUST_BE_TRUE.has(last) || last === "online" || last === "connected";
}

/** Is this a free-text error field ("lastError", "error_message")? */
export function isErrorText(words: string[]): boolean {
  const last = words.at(-1) ?? "";
  return ERROR_WORDS.has(last) || (last === "message" && ERROR_WORDS.has(words.at(-2) ?? ""));
}

/**
 * Whether a value is a health signal. undefined means it isn't one and should
 * be printed as ordinary data.
 */
export function toneFor(key: string, value: unknown): Tone | undefined {
  const words = lowerWords(key);
  const last = words.at(-1) ?? "";

  if (typeof value === "boolean") {
    if (words.includes("not") || words.includes("no")) return "neutral";
    // "update available" / "upgrade_available" is a nudge, not good health.
    if (words.includes("update") || words.includes("upgrade")) return value ? "warn" : "neutral";
    if (MUST_BE_TRUE.has(last)) return value ? "good" : "bad";
    if (GOOD_WHEN_TRUE.has(last)) return value ? "good" : "neutral";
    if (MUST_BE_FALSE.has(last)) return value ? "bad" : "neutral";
    if (WARN_WHEN_TRUE.has(last)) return value ? "warn" : "neutral";
    return "neutral";
  }

  if (typeof value !== "string" || value.trim() === "") return undefined;

  const v = value.trim().toLowerCase();
  if (isErrorText(words)) return NO_ERROR_VALUES.has(v) ? undefined : "bad";

  const statusKey = STATUS_WORDS.has(last);
  if (statusKey || PROBLEM_ONLY_KEYS.has(key.toLowerCase())) {
    if (BAD_VALUES.has(v)) return "bad";
    if (WARN_VALUES.has(v)) return "warn";
  }
  if (!statusKey) return undefined;
  if (GOOD_VALUES.has(v)) return "good";
  // An unknown word in a status field is still a status; a sentence isn't.
  return v.length <= 24 ? "neutral" : undefined;
}

export interface Problem {
  /** Labels from the root to the field, e.g. ["Redis", "Reachable"]. */
  path: string[];
  text: string;
  tone: "warn" | "bad";
}

/**
 * Collect every bad/warn field of a record, depth first. A list of objects is
 * reported once, as a count of affected rows, so a long table can't flood it.
 */
export function findProblems(obj: Record<string, unknown>, ctx: FormatContext = {}): Problem[] {
  const out: Problem[] = [];
  const walk = (node: Record<string, unknown>, path: string[], depth: number): void => {
    for (const [key, value] of Object.entries(node)) {
      const here = [...path, humanizeKey(key)];
      if (isPlainObject(value)) {
        if (depth < 4) walk(value, here, depth + 1);
        continue;
      }
      if (Array.isArray(value)) {
        const tones = value.filter(isPlainObject).map(worstTone);
        const bad = tones.filter((t) => t === "bad").length;
        const warn = tones.filter((t) => t === "warn").length;
        if (bad + warn > 0) {
          out.push({
            path: here,
            text: `${bad + warn} of ${value.length} need attention`,
            tone: bad > 0 ? "bad" : "warn",
          });
        }
        continue;
      }
      const tone = toneFor(key, value);
      if (tone === "bad" || tone === "warn") {
        out.push({ path: here, text: formatValue(key, value, ctx).text, tone });
      }
    }
  };
  walk(obj, [], 0);
  return out.sort((a, b) => Number(a.tone === "warn") - Number(b.tone === "warn"));
}

function worstTone(row: Record<string, unknown>): Tone | undefined {
  const tones = Object.entries(row).map(([k, v]) => toneFor(k, v));
  if (tones.includes("bad")) return "bad";
  return tones.includes("warn") ? "warn" : undefined;
}

// ---------------------------------------------------------------------------
// Values
// ---------------------------------------------------------------------------

const ISO_DATETIME = /^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?$/;
const TIME_WORDS = new Set([
  "at", "created", "date", "expires", "expiry", "modified", "seen", "time", "timestamp", "updated",
]);
/** Numbers under these names identify something, so 32400 must not become 32,400. */
const UNGROUPED_WORDS = new Set([
  "build", "code", "id", "index", "number", "pid", "port", "serial", "uid", "gid", "version", "year",
]);

/** Numbers that identify something rather than measure it (codes, ports, years). */
export function isIdentifierNumber(key: string): boolean {
  return UNGROUPED_WORDS.has(lowerWords(key).at(-1) ?? "");
}

/** The moment a value stands for, in ms, or undefined when it isn't a time. */
export function timeOf(key: string, value: unknown): number | undefined {
  if (typeof value === "string") {
    const ms = ISO_DATETIME.test(value) ? Date.parse(value) : NaN;
    return Number.isNaN(ms) ? undefined : ms;
  }
  if (typeof value !== "number" || !Number.isInteger(value)) return undefined;
  if (!TIME_WORDS.has(lowerWords(key).at(-1) ?? "")) return undefined;
  if (value >= 1e9 && value < 5e9) return value * 1000;
  return value >= 1e12 && value < 5e12 ? value : undefined;
}

/** Print one scalar. Objects and arrays fall back to compact JSON. */
export function formatValue(key: string, value: unknown, ctx: FormatContext = {}): Formatted {
  if (value === null || value === undefined) return { text: "" };
  if (typeof value === "boolean") return { text: value ? "Yes" : "No" };
  if (typeof value === "number") return formatNumber(key, value, ctx);
  if (typeof value === "string") return formatString(value, ctx);
  return { text: JSON.stringify(value) };
}

function formatString(value: string, ctx: FormatContext): Formatted {
  const iso = ISO_DATETIME.exec(value);
  if (iso) {
    // Without an offset the zone is unknown, so an age could be hours off.
    if (iso[1] === undefined) return { text: value.replace("T", " ").replace(/\.\d+$/, "") };
    const ms = Date.parse(value);
    if (!Number.isNaN(ms)) return formatTime(ms, value, ctx);
  }
  if (/^https?:\/\/\S+$/i.test(value) && URL.canParse(value)) return { text: value, href: value };
  return { text: value };
}

function formatNumber(key: string, value: number, ctx: FormatContext): Formatted {
  if (!Number.isFinite(value)) return { text: String(value) };
  const exact = String(value);

  if (SECONDS_UNIT.test(key) && value >= 0) {
    return { text: formatDuration(value), title: `${exact} seconds`, unitInText: true };
  }
  if (MILLIS_UNIT.test(key) && value >= 0) {
    if (value < 1000) return { text: `${trimNumber(value, ctx)} ms`, unitInText: true };
    return { text: formatDuration(value / 1000), title: `${exact} ms`, unitInText: true };
  }
  if (PERCENT_UNIT.test(key)) return { text: `${trimNumber(value, ctx)}%`, unitInText: true };

  const size = SIZE_UNIT.exec(key);
  if (size) {
    const unit = size[1] ?? size[2] ?? size[3] ?? "";
    if (unit.toLowerCase() === "bytes") {
      return { text: formatBytes(value, ctx), title: `${exact} bytes`, unitInText: true };
    }
    // Keep the unit the manifest chose; only its case is normalised.
    const label = unit.replace(/^[a-z]/, (c) => c.toUpperCase()).replace(/b$/, "B");
    return { text: `${trimNumber(value, ctx)} ${label}`, unitInText: true };
  }

  const ms = timeOf(key, value);
  if (ms !== undefined) return formatTime(ms, exact, ctx);
  if (isIdentifierNumber(key)) return { text: exact };

  const text = trimNumber(value, ctx);
  return text.replace(/[^\d.-]/g, "") === exact ? { text } : { text, title: exact };
}

// Building an Intl formatter costs far more than using one, and a table prints
// thousands of values with the same few settings.
const numberFormats = new Map<string, Intl.NumberFormat>();
const dateFormats = new Map<string, Intl.DateTimeFormat>();

function numberFormat(locale: string | undefined, opts: Intl.NumberFormatOptions): Intl.NumberFormat {
  const key = `${locale}${JSON.stringify(opts)}`;
  let format = numberFormats.get(key);
  if (format === undefined) numberFormats.set(key, (format = new Intl.NumberFormat(locale, opts)));
  return format;
}

function dateFormat(locale: string | undefined, opts: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const key = `${locale}${JSON.stringify(opts)}`;
  let format = dateFormats.get(key);
  if (format === undefined) dateFormats.set(key, (format = new Intl.DateTimeFormat(locale, opts)));
  return format;
}

/** Group thousands from 10,000 up and drop float noise (0.30000000000000004). */
function trimNumber(value: number, ctx: FormatContext): string {
  const opts: Intl.NumberFormatOptions = { useGrouping: Math.abs(value) >= 10_000 };
  if (!Number.isInteger(value)) {
    if (Math.abs(value) < 1) opts.maximumSignificantDigits = 3;
    else opts.maximumFractionDigits = 2;
  }
  return numberFormat(ctx.locale, opts).format(value);
}

export function formatDuration(seconds: number): string {
  if (seconds < 60) return `${Number(seconds.toFixed(1))}s`;
  const units: [number, string][] = [
    [86_400, "d"],
    [3_600, "h"],
    [60, "m"],
    [1, "s"],
  ];
  let rest = Math.floor(seconds);
  const i = units.findIndex(([size]) => rest >= size);
  // Two adjacent units are enough: "6d 2h", never "6d 2h 17m 3s".
  const parts: string[] = [];
  for (const [size, label] of units.slice(i, i + 2)) {
    const n = Math.floor(rest / size);
    rest -= n * size;
    if (n > 0) parts.push(`${n}${label}`);
  }
  return parts.join(" ");
}

function formatBytes(bytes: number, ctx: FormatContext): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let n = bytes;
  let i = 0;
  while (Math.abs(n) >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${trimNumber(Number(n.toFixed(1)), ctx)} ${units[i]}`;
}

function formatTime(ms: number, raw: string, ctx: FormatContext): Formatted {
  const date = new Date(ms);
  // Go and .NET both send year 1 for "not set".
  if (date.getUTCFullYear() <= 1) return { text: "Never", title: raw };

  const exact = dateFormat(ctx.locale, { dateStyle: "medium", timeStyle: "long" }).format(date);
  const delta = ms - (ctx.now ?? Date.now());
  const age = Math.abs(delta) / 1000;
  if (age < 60) return { text: delta <= 0 ? "Just now" : "In under a minute", title: exact };
  if (age < 30 * 86_400) {
    const [size, label] = age >= 86_400 ? [86_400, "d"] : age >= 3_600 ? [3_600, "h"] : [60, "m"];
    const n = `${Math.floor(age / (size as number))}${label}`;
    return { text: delta < 0 ? `${n} ago` : `in ${n}`, title: exact };
  }
  const day = dateFormat(ctx.locale, { dateStyle: "medium" }).format(date);
  return { text: day, title: exact };
}

/** Clock time in the viewer's zone, to tell apart rows an age would lump together. */
export function formatClock(ms: number, withDay: boolean, ctx: FormatContext = {}): string {
  return dateFormat(ctx.locale, {
    ...(withDay && { month: "short", day: "numeric" }),
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(ms));
}
