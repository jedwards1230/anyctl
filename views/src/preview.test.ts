import assert from "node:assert/strict";
import { test } from "node:test";
import {
  afterwards,
  doneTitle,
  fieldLabel,
  optionsOf,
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

const store = { service: "Store" };

test("titles, buttons and results name the thing", () => {
  const del = { method: "DELETE", url: "http://store.example/api/v3/items/7?deleteFiles=true" };
  const post = { method: "POST", url: "http://store.example/jobs/restock" };
  const create = { method: "PUT", url: "http://store.example/items/9", body: '{"name":"Oak tray"}' };
  const cases: [Partial<WritePreview>, string, string, string][] = [
    [{}, "Change 1 field on Blue mug?", "Send change", "Changed Blue mug."],
    [{ current: { known: true, unchanged: 2 } }, "Nothing would change on one of the items in Store", "Send change", "Changed one of the items in Store."],
    [{ request: del }, "Delete Blue mug?", "Delete", "Deleted Blue mug."],
    [{ request: del, current: unknown }, "Delete one of the items in Store?", "Delete", "Deleted one of the items in Store."],
    [{ request: { method: "DELETE", url: "http://store.example/items" }, current: unknown }, "Delete Items in Store?", "Delete", "Deleted Items in Store."],
    [{ request: post, current: unknown }, "Send this to Store?", "Send request", "Sent to Store: Jobs › Restock."],
    [{ request: create, current: unknown }, "Send Oak tray to Store?", "Send request", "Sent Oak tray to Store."],
    [{ request: { method: "job.run", url: "ws://x", jsonrpc: true }, current: unknown }, "Send this to Store?", "Send request", "Sent to Store: Job › Run."],
  ];
  for (const [over, title, label, done] of cases) {
    const p = preview(over);
    assert.deepEqual([titleOf(p, store), sendLabel(p), doneTitle(p, store)], [title, label, done]);
  }
  const named = { ...store, purpose: "start a restock job" };
  assert.equal(titleOf(preview({ request: post, current: unknown }), named), "Start a restock job?");
  assert.equal(doneTitle(preview({ request: post, current: unknown }), named), "Sent to Store: start a restock job.");
  assert.equal(optionsOf(preview({ request: del })), "Delete files: Yes");
  assert.equal(optionsOf(preview({ request: { ...del, url: "http://x/a?key=<redacted>&force" } })), "Force: Yes");
  assert.equal(fieldLabel("size.max_height"), "Size › Max height");
});

test("ids are left out of what a delete removes", () => {
  const fields = ["id", "shelf_id", "shelfId", "valid", "name"].map((field) => ({ field, value: "x" }));
  assert.deepEqual(rowsOf(preview({ current: { known: true, fields } })).map((r) => r.field), ["valid", "name"]);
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
          { field: "api_key", from: "<redacted>", to: "<redacted>" },
        ],
      },
    }),
  );
  assert.deepEqual(rows.map((r) => [r.from, r.to]), [["Yes", "No"], ["5", '"5"'], ["a, b", "none"], ["not set", "blue"], ["hidden", "hidden (new)"]]);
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
  const heads = (sent: WritePreview, again?: WritePreview): [string, boolean] => {
    const a = afterwards(sent, again, store);
    return [a.head, a.ok];
  };
  assert.deepEqual(heads(p, done), ["Changed Blue mug.", true]);
  assert.deepEqual(heads(p, p), ["Blue mug doesn't have every new value", false]);
  assert.match(afterwards(p, p, store).text, /still differs: Stock\./);
  // Not read back: accepted is all it says.
  assert.deepEqual(heads(p, undefined), ["Store accepted it: change Blue mug.", true]);
  const del = preview({ request: { method: "DELETE", url: "u" } });
  assert.deepEqual(heads(del, { ...del, current: { known: false, missing: true } }), ["Deleted Blue mug.", true]);
  assert.deepEqual(heads(del, del), ["Blue mug is still there", false]);
  assert.deepEqual(heads(del, { ...del, current: unknown }), ["Store accepted it: delete Blue mug.", true]);
});
