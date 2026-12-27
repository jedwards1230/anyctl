import assert from "node:assert/strict";
import { test } from "node:test";
import {
  findProblems,
  formatDuration,
  formatValue,
  guessPrimary,
  humanizeKey,
  isEmpty,
  orderKeys,
  readableKeys,
  toneFor,
} from "./format.ts";

const ctx = { now: Date.parse("2026-03-10T12:00:00Z"), locale: "en-US" };
const text = (key: string, value: unknown): string => formatValue(key, value, ctx).text;

test("humanizeKey", () => {
  const cases: [string, boolean, string][] = [
    ["mcp_protocol_version", false, "MCP protocol version"],
    ["statusMessage", false, "Status message"],
    ["magicDNS", false, "Magic DNS"],
    ["db", false, "DB"],
    ["ServerName", false, "Server name"],
    ["uptime_seconds", true, "Uptime"],
    ["uptime_seconds", false, "Uptime seconds"],
    ["uptimeSec", true, "Uptime"],
    ["freeGiB", true, "Free"],
    ["size_gb", true, "Size"],
    // A key that is only a unit has nothing left to show without it.
    ["bytes", true, "Bytes"],
    // Data used as keys stays exactly as it is.
    ["web-01", false, "web-01"],
    ["10.0.0.1", false, "10.0.0.1"],
    ["deadbeefcafe0123", false, "deadbeefcafe0123"],
  ];
  for (const [key, dropUnit, want] of cases) assert.equal(humanizeKey(key, dropUnit), want, key);
});

test("formatValue: numbers and units", () => {
  const cases: [string, unknown, string][] = [
    ["uptime_seconds", 526623, "6d 2h"],
    ["uptimeSec", 59, "59s"],
    ["response_time_ms", 142.4, "142.4 ms"],
    ["response_time_ms", 65_000, "1m 5s"],
    ["used_gb", 18432, "18,432 GB"],
    ["freeGiB", 12, "12 GiB"],
    ["size_bytes", 1_610_612_736, "1.5 GiB"],
    ["kilobytes", 5, "5"],
    ["cpu_percent", 12.345, "12.35%"],
    ["requests", 1234567, "1,234,567"],
    ["count", 9999, "9999"],
    ["spend", 0.30000000000000004, "0.3"],
    ["spend", 0.0000123456, "0.0000123"],
    // Identifiers are not quantities.
    ["port", 32400, "32400"],
    ["tmdbId", 603692, "603692"],
    ["build", 20260310, "20260310"],
    // The unit of a bare "uptime" is unknown.
    ["uptime", 5000, "5000"],
  ];
  for (const [key, value, want] of cases) assert.equal(text(key, value), want, `${key}=${value}`);
  // The tooltip carries the exact value, but only when the text lost some of it.
  assert.equal(formatValue("spend", 0.0000123456, ctx).title, "0.0000123456");
  assert.equal(formatValue("uptime_seconds", 526623, ctx).title, "526623 seconds");
  assert.equal(formatValue("requests", 1234567, ctx).title, undefined);
});

test("formatValue: times", () => {
  const cases: [string, unknown, string][] = [
    ["lastSeen", "2026-03-10T09:00:00Z", "3h ago"],
    ["lastSeen", "2026-03-10T09:00:00.1234567+00:00", "2h ago"],
    ["expires", "2026-03-12T13:00:00Z", "in 2d"],
    ["checked_at", "2026-03-10T11:59:30Z", "Just now"],
    ["created", "2024-06-01T12:00:00Z", "Jun 1, 2024"],
    ["created", 1773133200, "3h ago"],
    ["created_at", 1773133200000, "3h ago"],
    ["last_run", "0001-01-01T00:00:00Z", "Never"],
    // No offset: the zone is unknown, so no age is claimed.
    ["started", "2026-03-10T09:00:00", "2026-03-10 09:00:00"],
    ["date", "2026-03-10", "2026-03-10"],
    // Large numbers are only times under a time-like name.
    ["requests", 1773133200, "1,773,133,200"],
  ];
  for (const [key, value, want] of cases) assert.equal(text(key, value), want, `${key}=${value}`);
});

test("formatValue: only http(s) URLs become links", () => {
  assert.equal(formatValue("url", "https://example.com/a?b=1").href, "https://example.com/a?b=1");
  for (const v of ["javascript:alert(1)", "data:text/html,x", "see https://example.com", "http://"]) {
    assert.equal(formatValue("url", v).href, undefined, v);
  }
});

test("formatDuration skips zero units", () => {
  assert.equal(formatDuration(86_400), "1d");
  assert.equal(formatDuration(3_661), "1h 1m");
  assert.equal(formatDuration(0), "0s");
});

test("toneFor", () => {
  const cases: [string, unknown, ReturnType<typeof toneFor>][] = [
    ["reachable", false, "bad"],
    ["isHealthy", true, "good"],
    ["online", false, "neutral"],
    ["has_error", true, "bad"],
    ["has_error", false, "neutral"],
    ["blocked", true, "warn"],
    ["upgrade_available", true, "warn"],
    ["updateAvailable", false, "neutral"],
    ["monitored", false, "neutral"],
    ["not_ready", true, "neutral"],
    ["status", "Healthy", "good"],
    ["state", "DEGRADED", "warn"],
    ["state", "STOPPED", "neutral"],
    ["status", "FAULTED", "bad"],
    ["status", "Waiting for the next scheduled run", undefined],
    ["type", "error", "bad"],
    ["type", "movie", undefined],
    // A configured verbosity isn't a problem report.
    ["log_level", "ERROR", undefined],
    ["lastError", "connection refused", "bad"],
    ["error_message", "timeout", "bad"],
    ["error", "none", undefined],
    ["error", "", undefined],
    ["name", "error", undefined],
    ["count", 0, undefined],
  ];
  for (const [key, value, want] of cases) assert.equal(toneFor(key, value), want, `${key}=${value}`);
});

test("findProblems reports nested faults first, and a table once", () => {
  const got = findProblems(
    {
      upgrade_available: true,
      redis: { available: true, reachable: false },
      checks: [{ status: "ok" }, { status: "failed" }, { status: "down" }],
    },
    ctx,
  );
  assert.deepEqual(got, [
    { path: ["Redis", "Reachable"], text: "No", tone: "bad" },
    { path: ["Checks"], text: "2 of 3 need attention", tone: "bad" },
    { path: ["Upgrade available"], text: "Yes", tone: "warn" },
  ]);
  assert.deepEqual(findProblems({ name: "x", status: "ok" }), []);
});

test("orderKeys puts the name first, health next and ids last", () => {
  const keys = ["enabled", "id", "name", "reachable", "toolCount"];
  assert.equal(guessPrimary(keys), "name");
  assert.deepEqual(orderKeys(keys, "name"), ["name", "reachable", "enabled", "toolCount", "id"]);
  assert.deepEqual(orderKeys(["b", "a"], undefined), ["b", "a"]);
  assert.deepEqual(orderKeys(["message", "type"], undefined, (k) => k === "type"), ["type", "message"]);
  assert.equal(guessPrimary(["key_name", "user_alias"]), "user_alias");
  assert.equal(guessPrimary(["count", "total"]), undefined);
});

test("isEmpty keeps zero and false", () => {
  for (const v of [null, undefined, "", [], {}]) assert.equal(isEmpty(v), true);
  for (const v of [0, false, " ", [null], { a: null }]) assert.equal(isEmpty(v), false);
});

test("readableKeys leaves ids out unless nothing else is there", () => {
  assert.deepEqual(readableKeys({ id: 7, name: "Blue mug", quality_profile_id: 7, shelfId: 2, valid: true, tag_id: { a: 1 } }), ["name", "valid", "tag_id"]);
  assert.deepEqual(readableKeys({ id: 7, note: "" }), ["id", "note"]);
});
