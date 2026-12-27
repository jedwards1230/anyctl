/**
 * @file What a write preview says, as plain data: titles, rows and what became
 * of a sent write. No DOM access, so `node --test` can run it directly.
 */

import { formatValue, humanizeKey, isPlainObject } from "./format.ts";

/** Mirrors writePreview in internal/mcpserver/preview.go. */
export interface WritePreview {
  preview_tool: string;
  tool: string;
  arguments: Record<string, unknown>;
  created_at?: string;
  request: {
    method: string;
    url: string;
    headers?: Record<string, string>;
    body?: string;
    body_file?: string;
    jsonrpc?: boolean;
  };
  current: {
    known: boolean;
    reason?: string;
    missing?: boolean;
    label?: string;
    changes?: { field: string; from: unknown; to: unknown; new?: boolean }[];
    unchanged?: number;
    left_out?: string[];
    fields?: { field: string; value: unknown }[];
    more?: number;
    note?: string;
    version?: string;
  };
  warnings?: string[];
}

/** The preview in a tool result, or undefined when it isn't one. */
export function readPreview(value: unknown): WritePreview | undefined {
  if (!isPlainObject(value) || !isPlainObject(value.preview)) return undefined;
  const p = value.preview;
  const ok =
    typeof p.preview_tool === "string" &&
    typeof p.tool === "string" &&
    isPlainObject(p.arguments) &&
    isPlainObject(p.request) &&
    typeof p.request.method === "string" &&
    typeof p.request.url === "string" &&
    isPlainObject(p.current);
  return ok ? (p as unknown as WritePreview) : undefined;
}

export type Kind = "change" | "delete" | "send";

export function kindOf(p: WritePreview): Kind {
  if (p.request.jsonrpc) return "send";
  if (p.request.method === "DELETE") return "delete";
  return p.current.known ? "change" : "send";
}

/** Where a write goes, in words. `purpose` is what a named command is for. */
export interface About {
  service: string;
  purpose?: string;
}

const ID_LIKE = /\d|^[^/]{25,}$/;

/** The words of the request's address, without versions and ids. */
function places(p: WritePreview): { words: string[]; endsInId: boolean } {
  const path = p.request.jsonrpc
    ? p.request.method.split(/[./]/)
    : (p.request.url.replace(/^[a-z]+:\/\/[^/]*/i, "").split("?")[0] ?? "").split("/");
  const parts = path.map(plain).filter((s) => s !== "" && !/^(api|rest|v\d+)$/i.test(s));
  return {
    words: parts.filter((s) => !ID_LIKE.test(s)).map((s) => humanizeKey(s)),
    endsInId: ID_LIKE.test(parts.at(-1) ?? ""),
  };
}

function plain(text: string): string {
  try {
    return decodeURIComponent(text);
  } catch {
    return text;
  }
}

/** "Jobs › Restock": where a write goes when nothing else says it. */
export function placeOf(p: WritePreview): string {
  return places(p).words.join(" › ");
}

/** The record's own name, or the one the request gives a new record. */
function nameOf(p: WritePreview): string | undefined {
  if (p.current.label) return p.current.label;
  if (p.current.known) return undefined;
  const body = bodyOf(p);
  for (const k of ["name", "title", "label"]) {
    const v = body?.[k];
    if (typeof v === "string" && v.trim() !== "") return v.length > 80 ? `${v.slice(0, 80)}…` : v;
  }
  return undefined;
}

function bodyOf(p: WritePreview): Record<string, unknown> | undefined {
  try {
    const body: unknown = JSON.parse(p.request.body ?? "");
    return isPlainObject(body) ? body : undefined;
  } catch {
    return undefined; // The exact request still shows it.
  }
}

/** What the write is about: its name, else the kind of record and the service. */
export function thingOf(p: WritePreview, about: About): string {
  const name = nameOf(p);
  if (name) return name;
  const { words, endsInId } = places(p);
  const last = words.at(-1);
  if (!last) return `something in ${about.service}`;
  return endsInId ? `one of the ${last.toLowerCase()} in ${about.service}` : `${last} in ${about.service}`;
}

export function titleOf(p: WritePreview, about: About): string {
  const thing = thingOf(p, about);
  switch (kindOf(p)) {
    case "delete":
      return `Delete ${thing}?`;
    case "change": {
      const n = (p.current.changes?.length ?? 0) + (p.current.more ?? 0);
      if (n === 0) return `Nothing would change on ${thing}`;
      return `Change ${n === 1 ? "1 field" : `${n} fields`} on ${thing}?`;
    }
    default:
      if (about.purpose) return `${capital(about.purpose)}?`;
      return nameOf(p) ? `Send ${thing} to ${about.service}?` : `Send this to ${about.service}?`;
  }
}

/** The result, naming the thing. Only for a write the service accepted. */
export function doneTitle(p: WritePreview, about: About): string {
  switch (kindOf(p)) {
    case "delete":
      return `Deleted ${thingOf(p, about)}.`;
    case "change":
      return `Changed ${thingOf(p, about)}.`;
    default: {
      if (about.purpose) return `Sent to ${about.service}: ${about.purpose}.`;
      if (nameOf(p)) return `Sent ${thingOf(p, about)} to ${about.service}.`;
      const place = placeOf(p);
      return `Sent to ${about.service}${place ? `: ${place}` : ""}.`;
    }
  }
}

/** Options in the address, such as "Delete files: Yes". They can matter most. */
export function optionsOf(p: WritePreview): string {
  const query = p.request.jsonrpc ? "" : (p.request.url.split("?")[1] ?? "");
  const words: Record<string, string> = { true: "Yes", false: "No", "": "Yes" };
  return query
    .split("&")
    .filter((s) => s !== "" && !s.includes("redacted"))
    .map((s) => {
      const [k = "", v = ""] = s.split("=").map((x) => plain(x.replace(/\+/g, " ")));
      return `${humanizeKey(k)}: ${words[v] ?? v}`;
    })
    .join(", ");
}

export function capital(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

export function sendLabel(p: WritePreview): string {
  return { change: "Send change", delete: "Delete", send: "Send request" }[kindOf(p)];
}

/** "settings.max_age" -> "Settings › Max age" */
export function fieldLabel(field: string): string {
  return field
    .split(".")
    .map((part) => humanizeKey(part))
    .join(" › ");
}

export interface Row {
  field: string;
  /** Undefined: there is no earlier value to show. */
  from?: string;
  to: string;
}

function print(field: string, value: unknown): string {
  if (value === null || value === undefined) return "none";
  if (value === "") return "empty";
  if (value === "<redacted>") return "hidden";
  if (Array.isArray(value)) {
    if (value.length === 0) return "none";
    if (value.every((v) => typeof v !== "object")) return value.join(", ");
  }
  return formatValue(field.split(".").at(-1) ?? field, value).text;
}

/** One row per field the write sets, or per fact about what it deletes. */
export function rowsOf(p: WritePreview): Row[] {
  if (p.current.fields) {
    // An id tells a person nothing. The exact request still has it.
    return p.current.fields
      .filter((f) => !/(^|_)(id|uuid|guid)$/i.test(f.field) && !/[a-z]Id$/.test(f.field))
      .map((f) => ({ field: f.field, to: print(f.field, f.value) }));
  }
  if (p.current.known) {
    return (p.current.changes ?? []).map((c) => {
      let from = c.new ? "not set" : print(c.field, c.from);
      let to = print(c.field, c.to);
      if (from === to && to === "hidden") {
        to = "hidden (new)";
      } else if (from === to) {
        // Different values that read the same, such as 5 and "5".
        from = JSON.stringify(c.from);
        to = JSON.stringify(c.to);
      }
      return { field: c.field, from, to };
    });
  }
  // Nothing to compare with: list what the request sends.
  return Object.entries(bodyOf(p) ?? {}).map(([field, v]) => ({ field, to: print(field, v) }));
}

export function requestText(p: WritePreview): string {
  const r = p.request;
  if (r.jsonrpc) return `${r.url}\n${r.method} ${pretty(r.body ?? "[]")}`;
  const lines = [`${r.method} ${r.url}`];
  for (const [k, v] of Object.entries(r.headers ?? {}).sort()) lines.push(`${k}: ${v}`);
  if (r.body) lines.push("", pretty(r.body));
  if (r.body_file) lines.push("", `(body read from ${r.body_file} when it is sent)`);
  return lines.join("\n");
}

/** Indent JSON only when that can't alter it: a long number would be rounded. */
function pretty(body: string): string {
  try {
    const value: unknown = JSON.parse(body);
    const strip = (s: string): string => s.replace(/\s/g, "");
    return strip(JSON.stringify(value)) === strip(body) ? JSON.stringify(value, null, 2) : body;
  } catch {
    return body;
  }
}

/** Whether what the person looked at still holds. */
export function sameAsShown(shown: WritePreview, now: WritePreview): boolean {
  const key = (p: WritePreview): string =>
    JSON.stringify([
      p.tool,
      p.arguments,
      p.request,
      p.current.known,
      p.current.missing ?? false,
      p.current.version ?? "",
    ]);
  return key(shown) === key(now);
}

export type Outcome =
  /** The service took it. `text` is its answer. */
  | { state: "accepted"; text: string }
  /** The service answered with a refusal. */
  | { state: "refused"; text: string }
  /** It never left the server. */
  | { state: "not-sent"; text: string }
  /** It may or may not have happened. */
  | { state: "unknown"; text: string };

/**
 * What a finished tool call says about the write. Anything short of a clear
 * answer is "unknown": a lost answer must not look like a failure, or someone
 * sends the write again.
 */
export function outcomeOf(result: {
  isError?: boolean;
  structuredContent?: unknown;
  text?: string;
}): Outcome {
  const text = result.text ?? "";
  if (!result.isError) return { state: "accepted", text };
  const sc = isPlainObject(result.structuredContent) ? result.structuredContent : {};
  const status = typeof sc.status === "number" ? sc.status : undefined;
  switch (sc.class) {
    case "usage":
    case "auth":
    case "denied":
      return { state: "not-sent", text };
    case "decode":
      return { state: "accepted", text: `The answer couldn't be read: ${text}` };
    case "http":
      if (status !== undefined && status >= 400 && status < 500 && status !== 408) {
        return { state: "refused", text };
      }
      return { state: "unknown", text };
    default:
      return { state: "unknown", text };
  }
}

/** What reading the record again says after the service accepted the write. */
export function afterwards(
  p: WritePreview,
  again: WritePreview | undefined,
  about: About,
): { head: string; text: string; ok: boolean } {
  const thing = thingOf(p, about);
  const deleted = kindOf(p) === "delete";
  const unread = {
    ok: true,
    head: `${about.service} accepted it: ${deleted ? "delete" : "change"} ${thing}.`,
    text: "It couldn't be checked afterwards.",
  };
  if (!again || !p.current.known) return unread;
  if (deleted) {
    if (again.current.missing) return { ok: true, head: doneTitle(p, about), text: "Checked afterwards: it is gone." };
    if (!again.current.known) return unread;
    return { ok: false, head: `${thing} is still there`, text: `${about.service} accepted the delete, but may take a moment.` };
  }
  if (!again.current.known) return unread;
  const left = again.current.changes ?? [];
  if (left.length === 0) return { ok: true, head: doneTitle(p, about), text: "Checked afterwards: it has the values you sent." };
  return {
    ok: false,
    head: `${thing} doesn't have every new value`,
    text: `${about.service} accepted the change, but this still differs: ${left.map((c) => fieldLabel(c.field)).join(", ")}.`,
  };
}
