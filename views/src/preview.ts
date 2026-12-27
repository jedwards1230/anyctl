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

/** The path of the request, for a record without a name. */
export function pathOf(p: WritePreview): string {
  if (p.request.jsonrpc) return p.request.method;
  return p.request.url.replace(/^[a-z]+:\/\/[^/]*/i, "") || "/";
}

export function titleOf(p: WritePreview): string {
  const name = p.current.label || pathOf(p);
  switch (kindOf(p)) {
    case "delete":
      return `Delete ${name}?`;
    case "change": {
      const n = (p.current.changes?.length ?? 0) + (p.current.more ?? 0);
      if (n === 0) return `Nothing would change on ${name}`;
      return `Change ${n === 1 ? "1 field" : `${n} fields`} on ${name}?`;
    }
    default:
      return p.request.jsonrpc ? `Call ${name}?` : `Send ${p.request.method} ${name}?`;
  }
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
  if (Array.isArray(value)) {
    if (value.length === 0) return "none";
    if (value.every((v) => typeof v !== "object")) return value.join(", ");
  }
  return formatValue(field.split(".").at(-1) ?? field, value).text;
}

/** One row per field the write sets, or per fact about what it deletes. */
export function rowsOf(p: WritePreview): Row[] {
  if (p.current.fields) {
    return p.current.fields.map((f) => ({ field: f.field, to: print(f.field, f.value) }));
  }
  if (p.current.known) {
    return (p.current.changes ?? []).map((c) => {
      let from = c.new ? "not set" : print(c.field, c.from);
      let to = print(c.field, c.to);
      if (from === to) {
        // Different values that read the same, such as 5 and "5".
        from = JSON.stringify(c.from);
        to = JSON.stringify(c.to);
      }
      return { field: c.field, from, to };
    });
  }
  // Nothing to compare with: list what the request sends.
  try {
    const body: unknown = JSON.parse(p.request.body ?? "");
    if (isPlainObject(body)) {
      return Object.entries(body).map(([field, v]) => ({ field, to: print(field, v) }));
    }
  } catch {
    // The exact request still shows it.
  }
  return [];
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
export function afterwards(p: WritePreview, again: WritePreview | undefined): { text: string; ok: boolean } | undefined {
  if (!again || !p.current.known) return undefined;
  if (kindOf(p) === "delete") {
    if (again.current.missing) return { ok: true, text: "Checked afterwards: it is gone." };
    if (again.current.known) return { ok: false, text: "Checked afterwards: it is still there. The service may take a moment." };
    return undefined;
  }
  if (!again.current.known) return undefined;
  const left = again.current.changes ?? [];
  if (left.length === 0) return { ok: true, text: "Checked afterwards: the record matches the request." };
  const names = left.map((c) => fieldLabel(c.field)).join(", ");
  return { ok: false, text: `Checked afterwards: the record still differs in ${names}.` };
}
