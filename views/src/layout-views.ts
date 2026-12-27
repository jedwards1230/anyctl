/**
 * @file Draws the layouts a manifest can ask for by name. layouts.ts holds the
 * rules. Every row opens a page with all its fields, and every layout has a
 * button for the plain table.
 */

import { button, el } from "./dom";
import { formatValue, humanizeKey, isEmpty, toneFor } from "./format";
import {
  byUrgency,
  capacityHeadline,
  imageUrl,
  isOn,
  lackOf,
  lacks,
  levelOf,
  percentText,
  presenceHeadline,
  presenceWords,
  unlistedHosts,
  type Layout,
} from "./layouts";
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
  type Pages,
} from "./pages";
import { rowProblem, type Row } from "./summary";
import type { UiHints } from "./types";

/** Two full rows: four across, or three on a phone (the 520px rule in style.css). */
const firstTiles = (): number => (matchMedia("(max-width: 520px)").matches ? 6 : 8);
const MORE_TILES = 40;
const FIRST_LEVELS = 8;
const FIRST_PRESENT = 9;
/** However many are offline, some of those online show without asking. */
const MIN_ONLINE = 3;
const MORE_LINES = 40;
/** Pictures get one shape, near that of the first; beyond this they are cropped. */
const NARROWEST = 0.6;
const WIDEST = 1.8;

interface Context {
  rows: Row[];
  hints: UiHints;
  parts: ListParts;
  pages: Pages;
  name(row: Row): string;
  /** The hinted columns that the layout doesn't already show. */
  facts(row: Row): string;
}

const LAYOUTS: Record<Layout, { button: string; draw(ctx: Context, toTable: HTMLElement): HTMLElement }> = {
  grid: { button: "Pictures", draw: gridPage },
  capacity: { button: "Levels", draw: capacityPage },
  presence: { button: "Status", draw: presencePage },
};

/** `rows` come sorted when the manifest asks for an order. */
export function renderLayout(
  layout: Layout,
  rows: Row[],
  primary: string | undefined,
  hints: UiHints,
  parts: ListParts,
): HTMLElement {
  const root = el("div", "lc-explore");
  const shown = new Set(
    [primary, hints.image, hints.dim_unless, hints.total, hints.free, hints.used, hints.online, hints.since],
  );
  const columns = (hints.columns ?? []).filter((key) => !shown.has(key));
  const ctx: Context = {
    rows,
    hints,
    parts,
    pages: pagesIn(root),
    name: (row) => nameOf(row, primary) ?? nameOf(row, "id") ?? "No name",
    facts: (row) =>
      columns
        .filter((key) => !isEmpty(row[key]) && typeof row[key] !== "object")
        .map((key) => {
          const text = formatValue(key, row[key]).text;
          return typeof row[key] === "boolean" ? `${humanizeKey(key)}: ${text}` : text;
        })
        .join(", "),
  };
  const { button: label, draw } = LAYOUTS[layout];
  withTable(root, parts, label, (toTable) => draw(ctx, toTable)).showView();
  return root;
}

/** The headline with a control beside it, and a warning when the list is only a part. */
function top({ rows, parts }: Context, headline: string, control?: HTMLElement): HTMLElement[] {
  const text = el("p", "lc-head", headline);
  const head = [control ? el("div", "lc-headline", text, control) : text];
  if (parts.declaredTotal !== undefined) {
    head.push(el("p", "lc-tone-warn", `This result holds ${rows.length} of ${parts.declaredTotal}.`));
  }
  return head;
}

// ---------------------------------------------------------------------------
// Grid
// ---------------------------------------------------------------------------

function gridPage(ctx: Context, toTable: HTMLElement): HTMLElement {
  const { rows, hints, pages, parts } = ctx;
  const imageKey = hints.image!;
  const dimKey = hints.dim_unless;
  const dimmed = rows.filter((row) => lacks(row, dimKey));
  const lack = dimKey === undefined ? undefined : lackOf(dimKey, rows);
  const count = `${rows.length} item${rows.length === 1 ? "" : "s"}`;

  const grid = el("div", "lc-grid lc-scroll");
  let shaped = false;
  /** All tiles take the shape of the first picture that loads. */
  const shape = (img: HTMLImageElement): void => {
    if (shaped || img.naturalHeight === 0) return;
    shaped = true;
    const ratio = Math.min(WIDEST, Math.max(NARROWEST, img.naturalWidth / img.naturalHeight));
    grid.style.setProperty("--lc-ratio", String(ratio));
  };

  const tile = (row: Row): HTMLElement => {
    const name = ctx.name(row);
    const isDim = lacks(row, dimKey);
    const facts = [ctx.facts(row), isDim ? lack!.text : ""].filter(Boolean).join(", ");
    const btn = button(isDim ? "lc-tile lc-dim" : "lc-tile", "", () => {
      const own = picture(row[imageKey], name, hints);
      pages.open(rowPage(rows, row, parts, pages.back("All items"), name, own));
    });
    btn.append(picture(row[imageKey], name, hints, shape), cut(name));
    if (facts) btn.append(el("span", "lc-muted lc-small", facts));
    return btn;
  };
  // Tall boxes are for pictures. Without any, they only push the names apart.
  if (!rows.some((row) => imageUrl(row[imageKey], hints.image_hosts))) {
    grid.style.setProperty("--lc-ratio", String(WIDEST));
  }
  const draw = (list: Row[]): void => growing(grid, list, firstTiles(), MORE_TILES, tile);

  let controls: HTMLElement | undefined;
  if (lack && dimmed.length > 0 && dimmed.length < rows.length) {
    const label = lack.text.charAt(0).toUpperCase() + lack.text.slice(1);
    const choices = ([["All", rows], [label, dimmed]] as const).map(([text, list]) => {
      const choice = button("lc-choice", text, () => {
        for (const c of choices) c.setAttribute("aria-pressed", String(c === choice));
        draw(list);
      });
      choice.setAttribute("aria-pressed", String(list === rows));
      return choice;
    });
    controls = el("div", "lc-controls", ...choices, toTable);
  }

  draw(rows);
  const headline = lack && dimmed.length > 0 ? `${count}, ${dimmed.length} ${lack.counted}` : count;
  const page = el("div", "lc-page", ...top(ctx, headline, controls ? undefined : toTable));
  const unlisted = unlistedHosts(rows, imageKey, hints.image_hosts);
  if (unlisted.length > 0) {
    // The person can't change it; whoever wrote the manifest finds it here.
    console.warn(`anyctl view: pictures from ${unlisted.join(", ")} are not shown, because the manifest's image_hosts doesn't list them`);
    page.append(el("p", "lc-muted lc-small", "Some pictures can't be shown."));
  }
  if (controls) page.append(controls);
  page.append(grid);
  return page;
}

/** The row's picture, or its first letter when there is none to show. */
function picture(
  value: unknown,
  name: string,
  hints: UiHints,
  onLoad?: (img: HTMLImageElement) => void,
): HTMLElement {
  const box = el("span", "lc-pic");
  const placeholder = (): void => {
    box.classList.add("lc-pic-none");
    box.replaceChildren([...name][0]!.toUpperCase());
  };
  box.setAttribute("aria-hidden", "true"); // The name is always next to it.
  const url = imageUrl(value, hints.image_hosts);
  if (url === undefined) {
    placeholder();
    return box;
  }
  const img = el("img");
  img.alt = "";
  img.loading = "lazy";
  img.decoding = "async";
  img.referrerPolicy = "no-referrer";
  img.addEventListener("error", placeholder);
  img.addEventListener("load", () => onLoad?.(img));
  img.src = url;
  box.append(img);
  return box;
}

// ---------------------------------------------------------------------------
// Capacity
// ---------------------------------------------------------------------------

function capacityPage(ctx: Context, toTable: HTMLElement): HTMLElement {
  const { rows, hints, pages, parts } = ctx;
  const list = el("div", "lc-rows lc-scroll");
  growing(list, hints.sort?.by ? rows : byUrgency(rows, hints), FIRST_LEVELS, MORE_LINES, (row) => {
    const name = ctx.name(row);
    const level = levelOf(row, hints);
    const problem = rowProblem(row);
    const body = el("span", "lc-level", cut(name));
    if (problem) body.append(el("span", `lc-flag lc-tone-${toneFor(problem.key, problem.value)}`, problemText(problem)));
    if (level) {
      const meter = el("span", level.nearlyFull ? "lc-meter lc-meter-warn" : "lc-meter", el("span"));
      (meter.firstElementChild as HTMLElement).style.width = `${Math.min(100, level.percent)}%`;
      body.append(el("span", "lc-value", `${level.free} free`), meter);
    }
    const used = level ? `${percentText(level.percent)} of ${level.total} used` : "Its size isn't known";
    body.append(el("span", "lc-muted lc-small", [used, ctx.facts(row)].filter(Boolean).join(", ")));
    return line(() => pages.open(rowPage(rows, row, parts, pages.back("All levels"), name)), body);
  });
  return el(
    "div",
    "lc-page",
    ...top(ctx, capacityHeadline(rows, hints, ctx.name), toTable),
    list,
  );
}

// ---------------------------------------------------------------------------
// Presence
// ---------------------------------------------------------------------------

function presencePage(ctx: Context, toTable: HTMLElement): HTMLElement {
  const { rows, hints, pages, parts } = ctx;
  const online = hints.online!;
  const words = presenceWords(online, rows);
  const state = (row: Row): boolean | undefined => isOn(row[online]);

  // Who is missing comes first; who is there needs no action.
  const away = [...rows.filter((r) => state(r) === false), ...rows.filter((r) => state(r) === undefined)];
  const here = rows.filter((row) => state(row) === true);
  const list = el("div", "lc-rows lc-scroll");
  const shownAway = Math.min(away.length, FIRST_PRESENT - Math.min(MIN_ONLINE, here.length));

  const draw = (row: Row): HTMLElement => {
    const name = ctx.name(row);
    const is = state(row);
    const dot = el("span", is ? "lc-dot lc-dot-on" : "lc-dot");
    dot.setAttribute("role", "img");
    dot.setAttribute("aria-label", is === undefined ? "unknown" : is ? words.on : words.off);
    let text = ctx.facts(row);
    if (is === undefined) text = "Unknown";
    else if (!is && hints.since && !isEmpty(row[hints.since])) {
      text = formatValue(hints.since, row[hints.since]).text;
    }
    return line(
      () => pages.open(rowPage(rows, row, parts, pages.back("All rows"), name)),
      dot,
      cut(name),
      text !== "" && el("span", "lc-muted lc-when", text),
    );
  };
  if (away.length > shownAway) {
    // Long on both sides: each part grows by itself.
    const [first, second] = [el("div"), el("div")];
    growing(first, away, shownAway, MORE_LINES, draw);
    growing(second, here, MIN_ONLINE, MORE_LINES, draw);
    list.append(first, second);
  } else {
    growing(list, [...away, ...here], FIRST_PRESENT, MORE_LINES, draw);
  }
  return el(
    "div",
    "lc-page",
    ...top(ctx, presenceHeadline(rows.map(state), words), toTable),
    list,
  );
}
