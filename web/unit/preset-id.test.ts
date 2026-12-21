// Unit tests for the IDs of custom presets: saving or importing a preset
// replaces the one with its ID, so different presets must not share one.
import assert from "node:assert/strict";
import { test } from "node:test";

import { presetId, slug } from "../src/lib/preset-id.ts";

const bundled = [{ id: "web", title: "Web" }];
const valid = /^[a-z0-9][a-z0-9-]{0,62}$/; // api/openapi.yaml

/** Saves presets with these titles one after the other, as the UI does. */
function saveAll(titles: string[], custom: { id: string; title: string }[] = []) {
  for (const title of titles) {
    const id = presetId({ id: slug(title), title }, custom, bundled);
    assert.match(id, valid);
    custom = [...custom.filter((p) => p.id !== id), { id, title }];
  }
  return custom;
}

test("titles without Latin letters get different IDs", () => {
  assert.deepEqual(saveAll(["夏", "冬", "Лето"]), [
    { id: "custom-preset", title: "夏" },
    { id: "custom-preset-2", title: "冬" },
    { id: "custom-preset-3", title: "Лето" },
  ]);
});

test("titles that differ only in punctuation or their end get different IDs", () => {
  const long = "a".repeat(99);
  assert.equal(saveAll(["C", "C++", "C#", `${long}1`, `${long}2`]).length, 5);
});

test("saving under the same title updates the preset", () => {
  assert.equal(saveAll(["夏", "冬", "冬", "夏"]).length, 2);
});

test("a numbered preset is still found after the first one was deleted", () => {
  const custom = saveAll(["夏", "冬"]).filter((p) => p.title !== "夏");
  assert.deepEqual(saveAll(["冬"], custom), [{ id: "custom-preset-2", title: "冬" }]);
});

test("a title that looks like a numbered ID does not take it over", () => {
  assert.equal(saveAll(["preset 2", "夏", "冬"]).length, 3);
});

test("an imported preset keeps its ID if that is free", () => {
  assert.equal(presetId({ id: "team-web", title: "Team" }, [], bundled), "team-web");
});

test("importing the same preset again updates it", () => {
  const custom = [{ id: "team-web", title: "Team" }];
  assert.equal(presetId({ id: "team-web", title: "Team" }, custom, bundled), "team-web");
});

test("an imported preset does not replace another one with its ID", () => {
  const custom = saveAll(["冬"]);
  const imported = { id: "custom-preset", title: "夏" };
  const id = presetId(imported, custom, bundled);
  assert.equal(id, "custom-preset-2");
  // Importing the file again finds the same preset.
  assert.equal(presetId(imported, [...custom, { id, title: "夏" }], bundled), id);
});

test("an imported preset does not replace a bundled one", () => {
  assert.equal(presetId({ id: "web", title: "Mine" }, [], bundled), "custom-mine");
  assert.equal(
    presetId({ id: "web", title: "夏" }, [{ id: "custom-preset", title: "冬" }], bundled),
    "custom-preset-2",
  );
});
