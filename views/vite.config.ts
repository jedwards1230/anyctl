import path from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import { viteSingleFile } from "vite-plugin-singlefile";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

// Emit straight into the Go package that //go:embed's it, so a plain
// `go build` in the parent repo always has a built artifact available.
const GO_EMBED_DIR = path.resolve(__dirname, "../internal/mcpserver/views");

/** The page to build. A single-file build takes one input, so `npm run build` runs once per page. */
const VIEW = process.env.VIEW ?? "result";

export default defineConfig({
  plugins: [viteSingleFile()],
  build: {
    target: "es2020",
    // The first browsers with light-dark(). For older ones the CSS minifier
    // rewrites it to follow the computer's setting, not the host's theme.
    cssTarget: ["chrome123", "firefox120", "safari17.5"],
    cssMinify: true,
    minify: true,
    rollupOptions: {
      // Entries are named after their page (not index.html) so vite's
      // HTML-derived output filename is already the embedded one — no
      // postbuild rename needed.
      input: path.resolve(__dirname, `${VIEW}.html`),
    },
    outDir: GO_EMBED_DIR,
    // Never wipe internal/mcpserver/views/ — the Go worker's views.go
    // (//go:embed) lives alongside the built HTML.
    emptyOutDir: false,
  },
});
