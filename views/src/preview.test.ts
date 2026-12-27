import assert from "node:assert/strict";
import { test } from "node:test";
import {
  afterwards,
  fieldLabel,
  outcomeOf,
  readPreview,
  requestText,
  rowsOf,
  sameAsShown,
  sendLabel,
  titleOf,
  type WritePreview,
} from "./preview.ts";

function preview(over: Partial<WritePreview> = {}): WritePreview {
  return {
    preview_tool: "store_preview",
    tool: "store_put",
    arguments: { path: "/items/7" },
    request: { method: "PUT", url: "http://store.example/items/7", body: '{"stock":4}' },
    current: { known: true, label: "Blue mug", changes: [{ field: "stock", from: 3, to: 4 }], version: "a" },
    ...over,
  };
}
const unknown = { known: false, reason: "No record." };

test("readPreview takes only a complete preview", () => {
  assert.ok(readPreview({ preview: preview() }));
  for (const bad of [undefined, "x", {}, { preview: {} }, { result: [] }, { preview: { ...preview(), arguments: "x" } }]) {
    assert.equal(readPreview(bad), undefined);
  }
});

test("titles and buttons name what happens", () => {
  const del = { method: "DELETE", url: "http://store.example/items/7?files=true" };
  const cases: [Partial<WritePreview>, string, string][] = [
    [{}, "Change 1 field on Blue mug?", "Send change"],
    [{ current: { known: true, unchanged: 2 } }, "Nothing would change on /items/7", "Send change"],
    [{ request: del }, "Delete Blue mug?", "Delete"],
    [{ request: del, current: unknown }, "Delete /items/7?files=true?", "Delete"],
    [{ request: { method: "POST", url: "http://store.example/jobs" }, current: unknown }, "Send POST /jobs?", "Send request"],
    [{ current: unknown }, "Send PUT /items/7?", "Send request"],
    [{ request: { method: "job.run", url: "ws://x", jsonrpc: true }, current: unknown }, "Call job.run?", "Send request"],
  ];
  for (const [over, title, label] of cases) {
    assert.equal(titleOf(preview(over)), title);
    assert.equal(sendLabel(preview(over)), label);
  }
  assert.equal(fieldLabel("size.max_height"), "Size › Max height");
});

test("rows", () => {
  const rows = rowsOf(
    preview({
      current: {
        known: true,
        changes: [
          { field: "active", from: true, to: false },
          { field: "stock", from: 5, to: "5" },
          { field: "tags", from: ["a", "b"], to: [] },
          { field: "colour", from: null, to: "blue", new: true },
        ],
      },
    }),
  );
  assert.deepEqual(rows.map((r) => [r.from, r.to]), [["Yes", "No"], ["5", '"5"'], ["a, b", "none"], ["not set", "blue"]]);
  // Without a current value the rows are the request, and claim no "before".
  assert.deepEqual(rowsOf(preview({ current: unknown })), [{ field: "stock", to: "4" }]);
  assert.deepEqual(rowsOf(preview({ current: unknown, request: { method: "POST", url: "x", body: "a=1" } })), []);
});

test("the exact request stays exact", () => {
  assert.equal(
    requestText(preview({ request: { method: "PUT", url: "u", headers: { B: "<redacted>", A: "1" }, body: '{"a":[1]}' } })),
    'PUT u\nA: 1\nB: <redacted>\n\n{\n  "a": [\n    1\n  ]\n}',
  );
  const long = '{"id":9007199254740993}';
  assert.ok(requestText(preview({ request: { method: "PUT", url: "u", body: long } })).endsWith(long));
});

test("a changed record is noticed", () => {
  const p = preview();
  assert.ok(sameAsShown(p, { ...preview(), created_at: "2026-01-01T00:00:00Z" }));
  assert.ok(!sameAsShown(p, preview({ current: { ...p.current, version: "b" } })));
  assert.ok(!sameAsShown(p, preview({ current: { known: false, missing: true } })));
  assert.ok(!sameAsShown(p, preview({ request: { ...p.request, url: "http://other.example/items/7" } })));
});

test("only a clear answer counts as one", () => {
  const err = (sc?: unknown): string => outcomeOf({ isError: true, structuredContent: sc, text: "t" }).state;
  assert.equal(outcomeOf({ text: "{}" }).state, "accepted");
  assert.equal(err({ class: "http", status: 409 }), "refused");
  assert.equal(err({ class: "http", status: 408 }), "unknown");
  assert.equal(err({ class: "http", status: 502 }), "unknown");
  assert.equal(err({ class: "http" }), "unknown");
  assert.equal(err({ class: "network" }), "unknown");
  assert.equal(err({ class: "denied" }), "not-sent");
  assert.equal(err({ class: "auth" }), "not-sent");
  // It was sent and accepted, only the answer is broken.
  assert.equal(err({ class: "decode" }), "accepted");
  // A host's or gateway's own error says nothing about the write.
  assert.equal(err(), "unknown");
});

test("afterwards", () => {
  const p = preview();
  const done = preview({ current: { known: true, unchanged: 1 } });
  assert.equal(afterwards(p, done)?.ok, true);
  assert.deepEqual(afterwards(p, p), { ok: false, text: "Checked afterwards: the record still differs in Stock." });
  assert.equal(afterwards(preview({ current: unknown }), done), undefined);
  const del = preview({ request: { method: "DELETE", url: "u" } });
  assert.equal(afterwards(del, { ...del, current: { known: false, missing: true } })?.ok, true);
  assert.equal(afterwards(del, del)?.ok, false);
  assert.equal(afterwards(del, { ...del, current: unknown }), undefined);
});
