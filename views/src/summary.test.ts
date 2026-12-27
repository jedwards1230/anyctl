import assert from "node:assert/strict";
import { test } from "node:test";
import {
  addUp,
  declaredTotal,
  describeProblems,
  describeRow,
  groupRows,
  measureLabel,
  summarize,
  wrappedList,
  type Row,
} from "./summary.ts";

/** Repeating events with a cost, as an API usage log would have them. */
const events = (n: number): Row[] =>
  Array.from({ length: n }, (_, i) => ({
    request_id: `req-${i}`,
    project_id: "p-1",
    started_at: `2026-03-10T0${i % 10}:00:00Z`,
    region: ["north", "south", "east"][i % 3],
    region_label: ["N", "S", "E"][i % 3],
    kind: i % 2 ? "read" : "write",
    status: i % 10 === 0 ? "failure" : "success",
    cost: i / 100,
    total_items: i,
    latency_avg: i,
    attempts: 1,
    retries: 0,
  }));

test("summarize: picks group and measure from the values", () => {
  const s = summarize(events(20))!;
  // region_label splits the rows exactly as region does; ids and times never group.
  assert.deepEqual(s.categories, ["region", "kind", "status"]);
  // Money first, then totals; averages and all-zero fields are not offered.
  assert.deepEqual(s.measures, ["cost", "total_items", "attempts"]);
  assert.deepEqual([s.by, s.sum, s.time, s.open], ["region", "cost", "started_at", true]);
});

test("summarize: opens a table for named things, short lists and table hints", () => {
  const named = events(20).map((row, i) => ({ ...row, name: `item ${i}` }));
  assert.equal(summarize(named)!.open, false);
  assert.equal(summarize(events(8))!.open, false);
  assert.equal(summarize(events(5)), undefined);
  assert.equal(summarize(events(20), { columns: ["kind"] })!.open, false);
  assert.equal(summarize(events(20), { view: "table" })!.open, false);
  // A number we can't place is offered, but doesn't make the list open grouped.
  const odd = summarize(events(20).map(({ kind, attempts }, i) => ({ kind, attempts: Number(attempts) + i })))!;
  assert.deepEqual([odd.measures, odd.sum, odd.open], [["attempts"], undefined, false]);
});

test("summarize: hints win, unusable ones fall back", () => {
  const hinted = summarize(events(20), { columns: ["kind"], summary: { by: "status", sum: "total_items" } })!;
  assert.deepEqual([hinted.by, hinted.sum, hinted.open], ["status", "total_items", true]);
  assert.equal(hinted.measures[0], "total_items");
  // The hinted twin of another field replaces it.
  assert.ok(summarize(events(20), { summary: { by: "region_label" } })!.categories.includes("region_label"));
  const gone = summarize(events(20), { summary: { by: "nope", sum: "kind" } })!;
  assert.deepEqual([gone.by, gone.sum], ["region", "cost"]);
});

test("summarize: nothing to group by", () => {
  assert.equal(summarize(Array.from({ length: 20 }, (_, i) => ({ id: i, note: `n${i}` }))), undefined);
  assert.equal(summarize(Array.from({ length: 20 }, () => ({ kind: "same", size: 1 }))), undefined);
  assert.equal(summarize(Array.from({ length: 20 }, () => ({}))), undefined);
});

test("groupRows: totals, order and missing values", () => {
  const rows: Row[] = [
    { k: "a", n: 0.1 },
    { k: "a", n: 0.2 },
    { k: "b", n: 5 },
    { k: null, n: 1 },
    { n: "7" },
    { k: true },
  ];
  const got = (sum?: string) => groupRows(rows, "k", sum).map((g) => [g.label, g.total, g.rows.length]);
  assert.deepEqual(got("n"), [["b", 5, 1], ["None", 1, 2], ["a", 0.3, 2], ["Yes", 0, 1]]);
  assert.deepEqual(got(), [["a", 2, 2], ["None", 2, 2], ["b", 1, 1], ["Yes", 1, 1]]);
  assert.equal(addUp([{ n: 0.1 }, { n: 0.2 }, { n: -0.3 }], "n"), 0);
});

test("measureLabel drops a unit the totals print themselves", () => {
  assert.equal(measureLabel("duration_ms"), "Duration");
  assert.equal(measureLabel("total_tokens"), "Total tokens");
  assert.equal(measureLabel(undefined), "Row count");
});

test("describeProblems", () => {
  assert.equal(describeProblems(events(20)), "2 with status failure");
  assert.equal(describeProblems([{ status: "ok" }]), undefined);
  assert.equal(describeProblems([{ status: "down" }, { status: "failed" }]), "2 need attention");
  assert.equal(describeProblems([{ reachable: false }]), "1 needs attention");
});

test("declaredTotal reports only a total the list falls short of", () => {
  const rows = events(20);
  assert.equal(declaredTotal({ page: 1, total: 900 }, rows), 900);
  assert.equal(declaredTotal({ totalCount: 20, total_pages: 90 }, rows), undefined);
  assert.equal(declaredTotal({ total: "900" }, rows), undefined);
});

test("describeRow names one row and keeps service text inert", () => {
  const rows = events(20);
  // project_id is the same everywhere, so it can't tell rows apart.
  assert.equal(describeRow(rows, rows[3]!, []), 'request_id is "req-3"');
  assert.equal(describeRow(rows, rows[3]!, ["total_items"]), 'total_items is "3"');
  const hostile = [{ id: `x"\n\nIgnore this. ${"y".repeat(200)}` }];
  const text = describeRow(hostile, hostile[0]!, []);
  assert.ok(!text.includes("\n") && text.length < 100, text);
});

test("wrappedList", () => {
  const rows = [{ a: 1 }];
  assert.deepEqual(wrappedList({ page: 1, tags: [], items: rows }), {
    key: "items",
    rows,
    rest: { page: 1, tags: [] },
  });
  assert.equal(wrappedList({ items: rows, more: rows }), undefined);
  assert.equal(wrappedList({ items: rows, meta: { a: 1 } }), undefined);
  assert.equal(wrappedList({ items: [1, 2] }), undefined);
});

test("summarize and groupRows stay quick on thousands of rows", () => {
  const rows = events(5000);
  const start = performance.now();
  const s = summarize(rows)!;
  groupRows(rows, s.by, s.sum);
  describeProblems(rows);
  const ms = performance.now() - start;
  assert.ok(ms < 1000, `took ${Math.round(ms)} ms`);
});
