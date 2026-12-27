/**
 * @file Types for the anyctl tool-result seam.
 *
 * This mirrors (but does not import) the Go-side wrapper produced by
 * `executeAndRender` in internal/mcpserver. See the build contract for the
 * authoritative shape:
 *
 * ```json
 * {
 *   "result": <array | object | scalar | null>,
 *   "anyctl": {
 *     "service": "radarr", "command": "list", "title": "Radarr: library list",
 *     "ui": { "view": "table", "columns": ["id","title"], "primary": "title",
 *             "badges": {"monitored":"bool","hasFile":"bool"},
 *             "sort": {"by":"title","dir":"asc"},
 *             "drilldown": {"tool":"radarr_movie","arg":"arg0"} }
 *   }
 * }
 * ```
 *
 * Every field is treated as optional/untrusted at runtime — older or
 * malformed results must degrade gracefully, never throw.
 */

export type ViewKind = "table" | "record" | "tree" | "grid" | "capacity" | "presence";

export interface UiHints {
  view?: ViewKind;
  columns?: string[];
  /** Emphasized field, shown first unless `columns` sets the order. */
  primary?: string;
  /** field name -> badge style. Only "bool" is defined today. */
  badges?: Record<string, string>;
  sort?: { by?: string; dir?: "asc" | "desc" };
  drilldown?: Drilldown;
  /** Dotted path to the nested list the other hints describe. */
  rows?: string;
  /** Open the list grouped by one field, adding up another. */
  summary?: { by?: string; sum?: string };

  /** grid: the field with a picture's address, and the hosts it may be on. */
  image?: string;
  image_hosts?: string[];
  /** grid: rows where this field is false or empty are set back. */
  dim_unless?: string;

  /** capacity: numeric fields, either `free` or `used`, and a percentage. */
  total?: string;
  free?: string;
  used?: string;
  warn_above?: number;

  /** presence: the field that says a row is online, and since when it isn't. */
  online?: string;
  since?: string;
}

/**
 * The tool to call when a row is opened, with the row's `field` (its id when
 * there is none) in argument `arg`.
 * The server resolves the manifest's command id to this, and leaves it out
 * when the command can't be called that way.
 */
export interface Drilldown {
  tool: string;
  arg: string;
  field?: string;
}

export interface AnyctlMeta {
  service?: string;
  command?: string;
  title?: string;
  ui?: UiHints | null;
}

export interface AnyctlPayload {
  result: unknown;
  anyctl?: AnyctlMeta | null;
}

/** Type guard: does this look like our wrapper object (vs. some other/older shape)? */
export function isAnyctlPayload(value: unknown): value is AnyctlPayload {
  return (
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    "result" in (value as Record<string, unknown>)
  );
}
