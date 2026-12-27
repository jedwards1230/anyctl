/** @file Confirm View entry point: connects confirm.ts to the MCP Apps host. */

import { App } from "@modelcontextprotocol/ext-apps";
import type { CallToolResult } from "@modelcontextprotocol/client";
import { mountConfirm, type ConfirmHost } from "./confirm";
import { el } from "./dom";
import { applyHostContext, extractTextBlock } from "./host";
import { capital, outcomeOf, readPreview, type Outcome, type WritePreview } from "./preview";
import "./style.css";

const rootElement = document.getElementById("root");
if (!rootElement) throw new Error("anyctl confirm: #root element missing from document");
const root: HTMLElement = rootElement;

const app = new App({ name: "anyctl Confirm View", version: "1.0.0" });

/** The host may keep the call open while it asks the person to approve it. */
const SEND_TIMEOUT_MS = 10 * 60_000;

let mounted = false;

function makeHost(): ConfirmHost {
  const caps = app.getHostCapabilities();
  return {
    async look(p: WritePreview): Promise<WritePreview> {
      const res = await app.callServerTool({
        name: p.preview_tool,
        arguments: { tool: p.tool, arguments: p.arguments },
      });
      const again = res.isError ? undefined : readPreview(res.structuredContent);
      if (!again) throw new Error(extractTextBlock(res) ?? "The preview gave no answer.");
      return again;
    },
    ...(caps?.serverTools && {
      async send(p: WritePreview): Promise<Outcome> {
        try {
          const res = await app.callServerTool(
            { name: p.tool, arguments: p.arguments },
            { timeout: SEND_TIMEOUT_MS },
          );
          return outcomeOf({
            isError: res.isError,
            structuredContent: res.structuredContent,
            text: extractTextBlock(res),
          });
        } catch (err) {
          // Declined, timed out or disconnected: hosts don't say which.
          return { state: "unknown", text: err instanceof Error ? err.message : String(err) };
        }
      },
    }),
    report(text: string): void {
      if (!caps?.updateModelContext) return;
      app.updateModelContext({ content: [{ type: "text", text }] }).catch((err: unknown) => {
        console.error("anyctl confirm: host refused the context update", err);
      });
    },
  };
}

function fail(title: string, text = ""): void {
  if (mounted) return;
  const page = el("div", "lc-page lc-confirm", el("p", "lc-head", title), ...(text ? [el("p", "lc-muted", text)] : []));
  page.setAttribute("role", "status");
  root.replaceChildren(page);
}

function handleResult(result: CallToolResult): void {
  // A repeated result must not put a Send button back after a send.
  if (mounted) return;
  if (result.isError) {
    fail("There is nothing to send", "The preview didn't work. Ask in the chat what went wrong.");
    return;
  }
  const preview = readPreview(result.structuredContent);
  if (!preview) {
    fail("This preview can't be shown", "Ask in the chat to try it again.");
    return;
  }
  const meta = (result.structuredContent as { anyctl?: { service?: unknown; title?: unknown } }).anyctl;
  const service = typeof meta?.service === "string" && meta.service !== "" ? meta.service : "the service";
  mounted = true;
  // "Store: start a restock job" says what a named command is for; a generic
  // verb's title only repeats its name.
  const title = typeof meta?.title === "string" ? meta.title : "";
  const purpose = title.includes(": ") ? title.slice(title.indexOf(": ") + 2) : undefined;
  mountConfirm(root, preview, { service: capital(service), purpose }, makeHost());
}

app.ontoolresult = (result) => {
  try {
    handleResult(result);
  } catch (err) {
    mounted = false;
    console.error("anyctl confirm: the preview can't be drawn", err);
    fail("This preview can't be shown", "Ask in the chat to try it again.");
  }
};
app.ontoolcancelled = () => fail("This was stopped before it finished.");
app.onerror = (err) => console.error("anyctl confirm: MCP Apps error", err);
app.onhostcontextchanged = applyHostContext;
app.onteardown = async () => ({});

app
  .connect()
  .then(() => {
    const ctx = app.getHostContext();
    if (ctx) applyHostContext(ctx);
  })
  .catch((err: unknown) => {
    console.error("anyctl confirm: no connection to the host", err);
    fail("This view couldn't connect to the chat", "Close it and open it again.");
  });
