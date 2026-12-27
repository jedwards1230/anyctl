/** @file What every View does with its host: theme, insets, plain-text results. */

import {
  applyDocumentTheme,
  applyHostFonts,
  applyHostStyleVariables,
  type McpUiHostContext,
} from "@modelcontextprotocol/ext-apps";
import type { CallToolResult } from "@modelcontextprotocol/client";

export function applyHostContext(ctx: McpUiHostContext): void {
  try {
    if (ctx.theme) {
      applyDocumentTheme(ctx.theme);
    }
    if (ctx.styles?.variables) {
      applyHostStyleVariables(ctx.styles.variables);
    }
    if (ctx.styles?.css?.fonts) {
      applyHostFonts(ctx.styles.css.fonts);
    }
    if (ctx.safeAreaInsets) {
      const docStyle = document.documentElement.style;
      docStyle.setProperty("--lc-safe-top", `${ctx.safeAreaInsets.top}px`);
      docStyle.setProperty("--lc-safe-right", `${ctx.safeAreaInsets.right}px`);
      docStyle.setProperty("--lc-safe-bottom", `${ctx.safeAreaInsets.bottom}px`);
      docStyle.setProperty("--lc-safe-left", `${ctx.safeAreaInsets.left}px`);
    }
    if (ctx.containerDimensions) {
      const dims = ctx.containerDimensions;
      const height = "height" in dims ? dims.height : dims.maxHeight;
      const docStyle = document.documentElement.style;
      if (height === undefined) {
        docStyle.removeProperty("--lc-host-height");
      } else {
        docStyle.setProperty("--lc-host-height", `${height}px`);
      }
    }
  } catch (err) {
    // Theming is cosmetic — never let it block rendering the actual result.
    console.error("anyctl view: failed applying host context", err);
  }
}

export function extractTextBlock(result: CallToolResult): string | undefined {
  const block = result.content?.find(
    (c): c is { type: "text"; text: string } => c.type === "text",
  );
  return block?.text;
}
