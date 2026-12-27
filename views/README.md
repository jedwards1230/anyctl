# views/ — anyctl MCP Apps result View

A small Vite + TypeScript, vanilla-JS (no framework) project that builds the
single self-contained HTML file anyctl serves as its universal MCP Apps
result View: a shape-adaptive table / record / tree renderer for any read
tool's `structuredContent`. See `internal/mcpserver/views/views.go` for how
the Go side embeds and serves it, and the MCP section of the repo
`AGENTS.md`/README for the wire contract.

## Build

```bash
cd views
npm ci
npm run build
```

`npm run build` runs `tsc --noEmit` (typecheck) then `vite build`, which
inlines all JS/CSS into one file via `vite-plugin-singlefile` and writes it
straight to:

```
internal/mcpserver/views/result.html
```

(`vite.config.ts` sets `build.outDir` to that path and `emptyOutDir: false`
so it never touches `views.go`/`views_test.go` living alongside it.) A plain
`go build` never needs npm — the built `result.html` is committed.

**Rebuild and commit `result.html` in the same change as any `views/` edit.**
`views/` is dev-only for releases, so the committed `result.html` is what
ships. The `Views` CI workflow rebuilds from `views/` (Node 24, `npm ci`) and
fails if `result.html` differs; the build is deterministic, so a fresh
rebuild always matches.

## Dev loop

```bash
npm run dev      # vite dev server, for iterating on src/ with HMR
npm run watch    # vite build --watch, rebuilds result.html on save
```

For an end-to-end loop against a live `anyctl mcp --http` server, set
`ANYCTL_VIEWS_DIR=$PWD` (mirrors `ANYCTL_CONFIG_DIR`) so the Go binary reads
`result.html` straight off disk instead of the embedded copy — no Go rebuild
needed while iterating on `views/`.

## Layout

- `result.html` — the Vite entry point (named to match the build's output
  filename — no postbuild rename needed).
- `src/main.ts` — MCP Apps SDK lifecycle: registers `ontoolresult` and the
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
