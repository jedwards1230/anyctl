# views/ — anyctl MCP Apps Views

A small Vite + TypeScript, vanilla-JS (no framework) project that builds the
self-contained HTML files anyctl serves as MCP Apps Views:

- `result.html`, a shape-adaptive table / record / tree renderer for any read
  tool's `structuredContent`;
- `confirm.html`, which shows a `<svc>_preview` result and sends that write when
  the person says so.

See `internal/mcpserver/views/views.go` for how
the Go side embeds and serves it, and the MCP section of the repo
`AGENTS.md`/README for the wire contract.

## Build

```bash
cd views
npm ci
npm run build
```

`npm run build` runs `tsc --noEmit` (typecheck) then `vite build` once per page
(`VIEW=result`, `VIEW=confirm`), which inlines all JS/CSS into one file via
`vite-plugin-singlefile` and writes it straight to:

```
internal/mcpserver/views/<page>.html
```

(`vite.config.ts` sets `build.outDir` to that path and `emptyOutDir: false`
so it never touches `views.go`/`views_test.go` living alongside it.) A plain
`go build` never needs npm — the built pages are committed.

**Rebuild and commit the pages in the same change as any `views/` edit.**
`views/` is dev-only for releases, so the committed pages are what
ships. The `Views` CI workflow rebuilds from `views/` (Node 24, `npm ci`) and
fails if one differs; the build is deterministic, so a fresh
rebuild always matches.

`build.cssTarget` must stay at browsers that know `light-dark()`. For older ones the
minifier rewrites it to follow the computer's setting instead of the host's theme.
`views_test.go` checks the built pages for it.

## Dev loop

```bash
npm run dev      # vite dev server, for iterating on src/ with HMR
npm run watch    # vite build --watch, rebuilds result.html on save (VIEW=confirm for the other page)
```

For an end-to-end loop against a live `anyctl mcp --http` server, set
`ANYCTL_VIEWS_DIR=$PWD` (mirrors `ANYCTL_CONFIG_DIR`) so the Go binary reads
`result.html` straight off disk instead of the embedded copy — no Go rebuild
needed while iterating on `views/`.

## Layout

- `result.html`, `confirm.html` — the Vite entry points (named to match the build's
  output filename — no postbuild rename needed).
- `src/host.ts` — what both pages do with the host: theme, fonts, insets, text results.
- `src/confirm-main.ts` — the confirm page's SDK side: runs the preview again, calls
  the write tool, tells the model what the person decided.
- `src/confirm.ts` — the confirm page itself. Its header lists the rules that keep the
  button safe; keep them.
- `src/preview.ts` — the words and rows of a preview, and how to read a finished write.
  Anything short of a clear answer is "unknown". No DOM, covered by
  `src/preview.test.ts`.
- `src/main.ts` — the result page's MCP Apps SDK lifecycle: registers `ontoolresult` and the
  host-theme handlers before `app.connect()`, extracts the anyctl result
  wrapper from `structuredContent` (falling back to text content, then to a
  plain empty state — never throws to a blank screen).
- `src/format.ts` — the field heuristics: labels, units, dates, and which values
  mean good or bad, decided from the key name and value only. Never add a rule
  for one service; anything not clearly recognised stays as it came. No DOM, so
  `src/format.test.ts` covers it (`npm test`, Node's built-in runner).
- `src/summary.ts` — the analysis behind a grouped list: which fields can group
  the rows, which can be added up, what to start with, and whether the list opens
  grouped or as a table. Same rules as `format.ts`: names and values only, no DOM,
  covered by `src/summary.test.ts`.
- `src/explore.ts` — draws that grouped list and the steps into it (group, row).
- `src/layouts.ts` — the rules behind the layouts a manifest asks for by name (`grid`,
  `capacity`, `presence`), including which picture addresses may load. No DOM, covered
  by `src/layouts.test.ts`. `src/layout-views.ts` draws them.
- `src/pages.ts` — what the list views share: pages that go back, lines, growing
  lists, the page for one row, and the switch to the table.
- `src/dom.ts` — small element helpers. Text goes in as text nodes only.
- `src/render.ts` — host-agnostic shape-adaptive renderer (record / table /
  chips / tree). Builds DOM nodes, never HTML strings, so result data can't
  inject markup. Takes a small `RenderHost` abstraction for the table
  drilldown feature instead of depending on the SDK directly, so it can be
  exercised by other harnesses without a real MCP Apps host. Tables draw 200 rows
  at a time; the filter and sort cover all of them.
- `src/types.ts` — the `AnyctlPayload`/`UiHints` types mirroring the Go-side
  `structuredContent` wrapper (`{ result, anyctl: { service, command, title,
  ui } }`).
- `src/style.css` — styling via CSS custom properties the host sets
  (`applyHostStyleVariables`), each with a sane standalone fallback.
  No viewport-height units (`vh`, `dvh`, ...): hosts size the frame to the
  content, so heights must not come from the frame. Scrolling panels use
  `--lc-panel-max` (600px, less when the host reports a smaller container),
  and safe-area insets are added to the padding. `views_test.go` checks both
  on the built file.

## SDK

Built on `@modelcontextprotocol/ext-apps` (vanilla-JS `App` class, no
framework) — see `/tmp/mcp-ext-apps/examples/basic-server-vanillajs` for the
upstream reference this project is based on. The UI resource MIME type the
host expects is `RESOURCE_MIME_TYPE` from `@modelcontextprotocol/ext-apps/server`,
currently `"text/html;profile=mcp-app"`.
