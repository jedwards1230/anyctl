import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byUrgency,
  capacityHeadline,
  imageUrl,
  isOn,
  lackOf,
  lacks,
  layoutFor,
  levelOf,
  percentText,
  presenceHeadline,
  presenceWords,
  unlistedHosts,
} from "./layouts.ts";
import type { Row } from "./summary.ts";

const HOSTS = ["images.example.com"];

test("a picture loads only over https from a listed host", () => {
  const ok = "https://images.example.com/a.png?w=200";
  assert.equal(imageUrl(ok, HOSTS), ok);
  for (const refused of [
    "http://images.example.com/a.png",
    "https://images.example.com.evil.example/a.png",
    "https://evil.example/images.example.com/a.png",
    "https://sub.images.example.com/a.png",
    "https://images.example.com@evil.example/a.png",
    "https://user:pw@images.example.com/a.png",
    "https://images.example.com:8443/a.png",
    "//images.example.com/a.png",
    "/a.png",
    "javascript:alert(1)",
    "data:image/png;base64,AAAA",
    "",
    null,
    7,
    { url: ok },
  ]) {
    assert.equal(imageUrl(refused, HOSTS), undefined, String(refused));
  }
  assert.equal(imageUrl(ok, undefined), undefined, "no list allows nothing");
  assert.equal(imageUrl(ok, []), undefined);
});

test("names the hosts that are missing from the list", () => {
  const rows = [
    { p: "https://images.example.com/1" },
    { p: "https://b.example.net/1" },
    { p: "https://b.example.net/2" },
    { p: "nope" },
    {},
  ];
  assert.deepEqual(unlistedHosts(rows, "p", HOSTS), ["b.example.net"]);
  assert.deepEqual(unlistedHosts(rows, "p", undefined), ["images.example.com", "b.example.net"]);
});

test("a layout needs its fields, else the shape decides", () => {
  const rows = [{ name: "a", on: true, total: 10, free: 4, pic: null }];
  assert.equal(layoutFor(rows, { view: "grid", image: "pic" }), "grid");
  assert.equal(layoutFor(rows, { view: "grid", image: "gone" }), undefined);
  assert.equal(layoutFor(rows, { view: "capacity", total: "total", free: "free" }), "capacity");
  assert.equal(layoutFor(rows, { view: "capacity", total: "total", used: "gone" }), undefined);
  assert.equal(layoutFor(rows, { view: "presence", online: "on" }), "presence");
  assert.equal(layoutFor(rows, { view: "presence", online: "gone" }), undefined);
  assert.equal(layoutFor(rows, { view: "table", image: "pic" }), undefined);
  assert.equal(layoutFor(rows, undefined), undefined);
});

test("says what a row lacks", () => {
  const lack = (key: string, value: unknown): string[] => {
    const { text, counted } = lackOf(key, [{ [key]: value }]);
    return [text, counted];
  };
  assert.deepEqual(lack("has_file", false), ["no file", "with no file"]);
  assert.deepEqual(lack("hasFile", true), ["no file", "with no file"]);
  assert.deepEqual(lack("isAvailable", false), ["not available", "not available"]);
  assert.deepEqual(lack("monitored", false), ["not monitored", "not monitored"]);
  assert.deepEqual(lack("size_gb", 0), ["no size", "with no size"]);
  assert.deepEqual(lack("DNS_name", ""), ["no DNS name", "with no DNS name"]);
  assert.deepEqual(lack("not_found", false), ["Not found: No", "with Not found: No"]);
  assert.deepEqual([false, 0, "", null, undefined, [], true, 3, "x"].map((v) => lacks({ v }, "v")), [
    true, true, true, true, true, true, false, false, false,
  ]);
  assert.equal(lacks({}, undefined), false);
});

test("works out how full a row is, from free or from used", () => {
  const free = { total: "size_gb", free: "free_gb" };
  assert.deepEqual(levelOf({ size_gb: 200, free_gb: 50 }, free), {
    percent: 75,
    total: "200 GB",
    free: "50 GB",
    nearlyFull: false,
  });
  const used = { total: "size_gb", used: "used_gb", warn_above: 50 };
  assert.deepEqual(levelOf({ size_gb: 200, used_gb: 150 }, used), {
    percent: 75,
    total: "200 GB",
    free: "50 GB",
    nearlyFull: true,
  });
  assert.equal(levelOf({ size_gb: 200, used_gb: 100 }, used)?.nearlyFull, false, "50 is not above 50");
  // Over its quota is possible; more free than there is is not.
  assert.equal(levelOf({ size_gb: 200, used_gb: 220 }, used)?.free, "0 GB");
  assert.equal(levelOf({ size_gb: 200, free_gb: 220 }, free), undefined);
  for (const size_gb of [0, null, "200", -1, NaN]) {
    assert.equal(levelOf({ size_gb, free_gb: 0 }, free), undefined, String(size_gb));
  }
});

test("a rounded percentage never claims full or empty", () => {
  assert.deepEqual([0, 0.2, 1.4, 99.7, 100, 110].map(percentText), [
    "0%", "Under 1%", "1%", "99%", "100%", "110%",
  ]);
});

const pools: Row[] = [
  { name: "bulk", healthy: true, size_gb: 100, free_gb: 40 },
  { name: "fast", healthy: false, size_gb: 100, free_gb: 70 },
  { name: "backup", healthy: true, size_gb: 100, free_gb: 9 },
];
const level = { total: "size_gb", free: "free_gb" };
const name = (row: Row): string => String(row["name"]);

test("the capacity headline names what needs a look", () => {
  assert.equal(capacityHeadline(pools, level, name), "fast needs a look, backup is nearly full");
  assert.equal(capacityHeadline([pools[0]!], level, name), "bulk has room");
  assert.equal(capacityHeadline([pools[0]!, pools[0]!], level, name), "All 2 have room");
  assert.equal(capacityHeadline([pools[0]!, { name: "new" }], level, name), "1 of 2 have room");
  const full = { name: "x", size_gb: 5, free_gb: 0 };
  assert.equal(capacityHeadline([full], level, name), "x is full");
  assert.equal(capacityHeadline([full, full], level, name), "x and x are full");
  assert.equal(capacityHeadline([full, full, full], level, name), "3 are full");
});

test("problems come first, then what is nearly full, then the fullest", () => {
  const more = [{ name: "new" }, { name: "half", size_gb: 100, free_gb: 50 }, ...pools];
  assert.deepEqual(byUrgency(more, level).map(name), ["fast", "backup", "bulk", "half", "new"]);
});

test("reads who is online from flags and status words", () => {
  assert.deepEqual([true, 1, "Online", "connected", "true"].map(isOn), [true, true, true, true, true]);
  assert.deepEqual([false, 0, "offline", "sleeping", "false"].map(isOn), [
    false, false, false, false, false,
  ]);
  assert.deepEqual([undefined, null, "", " ", {}, 7].map(isOn), Array(6).fill(undefined));
});

test("counts who is online in the field's own words", () => {
  const online = presenceWords("online", [{ online: true }]);
  assert.equal(presenceHeadline([true, true, false], online), "2 online, 1 offline");
  assert.equal(presenceHeadline([true, undefined], online), "1 online, 0 offline, 1 unknown");
  assert.deepEqual(presenceWords("isConnected", [{ isConnected: false }]), {
    on: "connected",
    off: "not connected",
  });
  assert.deepEqual(presenceWords("state", [{ state: "up" }]), { on: "online", off: "offline" });
});
