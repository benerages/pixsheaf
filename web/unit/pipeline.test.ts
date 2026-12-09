// Unit tests for the pipeline builder; run with `pnpm test` (node:test,
// which runs TypeScript directly by stripping the types).
import assert from "node:assert/strict";
import { test } from "node:test";

import { buildPipeline, defaultSettings, type Settings } from "../src/lib/pipeline.ts";

function convertParams(s: Settings): unknown[] {
  return buildPipeline(s)
    .steps.filter((step) => step.op === "convert")
    .map((step) => ("params" in step ? step.params : undefined));
}

test("keep format ignores a lossless setting left over from WebP", () => {
  const s: Settings = {
    ...defaultSettings,
    format: "keep",
    compression: "quality",
    quality: 70,
    lossless: true,
  };
  for (const params of convertParams(s)) {
    assert.equal((params as { lossless?: boolean }).lossless, undefined);
    assert.equal((params as { quality?: number }).quality, 70);
  }
});

test("keep format with a target size applies it to WebP sources", () => {
  const s: Settings = {
    ...defaultSettings,
    format: "keep",
    compression: "size",
    targetKb: 200,
    lossless: true,
  };
  const webp = buildPipeline(s).steps.find(
    (step) => step.op === "convert" && "when" in step && step.when?.sourceFormat?.includes("webp"),
  );
  assert.ok(webp && "params" in webp);
  assert.deepEqual(webp.params, { format: "webp", targetSizeKb: 200 });
});

test("an explicit WebP output honours lossless", () => {
  const s: Settings = {
    ...defaultSettings,
    format: "webp",
    compression: "quality",
    lossless: true,
  };
  assert.deepEqual(convertParams(s), [{ format: "webp", lossless: true }]);
});
