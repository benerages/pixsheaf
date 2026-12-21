// Unit tests for collecting picked and dropped files; run with `pnpm test`.
import assert from "node:assert/strict";
import { test } from "node:test";

import { fromDataTransfer, fromInput, nameFilter, sift } from "../src/lib/files.ts";

const filter = nameFilter(null);
const picked = (...names: string[]) => names.map((path) => ({ file: new File([], path), path }));

test("a selection beyond the limit is marked as truncated", () => {
  const result = sift(picked("a.png", "b.png", "c.png"), filter, 2);
  assert.deepEqual(
    result.files.map((f) => f.path),
    ["a.png", "b.png"],
  );
  assert.equal(result.truncated, true);
});

test("a selection that just fits is not truncated", () => {
  assert.equal(sift(picked("a.png", "b.png"), filter, 2).truncated, false);
});

test("unsupported and system files beyond the limit do not count", () => {
  const result = sift(picked("a.png", "b.png", "notes.txt", ".DS_Store"), filter, 2);
  assert.equal(result.truncated, false);
  assert.deepEqual(result.removed, ["notes.txt"]);
});

test("the file picker reports a truncated selection", () => {
  const list = [new File([], "a.png"), new File([], "b.png")] as unknown as FileList;
  assert.equal(fromInput(list, filter, 1).truncated, true);
});

/** A dropped folder whose files are counted when they are read. */
function droppedFolder(names: string[]): { dt: DataTransfer; read: string[] } {
  const read: string[] = [];
  const children = names.map((name) => ({
    isFile: true,
    isDirectory: false,
    name,
    file: (resolve: (f: File) => void) => {
      read.push(name);
      resolve(new File([], name));
    },
  }));
  const chunks = [children, []];
  const folder = {
    isFile: false,
    isDirectory: true,
    name: "Holiday",
    createReader: () => ({
      readEntries: (resolve: (e: unknown[]) => void) => resolve(chunks.shift() ?? []),
    }),
  };
  const dt = { items: [{ kind: "file", webkitGetAsEntry: () => folder }], files: [] };
  return { dt: dt as unknown as DataTransfer, read };
}

test("a dropped folder beyond the limit is marked as truncated", async () => {
  const { dt, read } = droppedFolder(["a.png", "b.png", "c.png", "d.png"]);
  const result = await fromDataTransfer(dt, filter, 2);
  assert.equal(result.truncated, true);
  assert.equal(result.files.length, 2);
  assert.deepEqual(read, ["a.png", "b.png"], "files beyond the limit are not read");
});

test("a dropped folder that just fits is not truncated", async () => {
  const { dt } = droppedFolder(["a.png", "b.png", "notes.txt"]);
  const result = await fromDataTransfer(dt, filter, 2);
  assert.equal(result.truncated, false);
  assert.deepEqual(result.removed, ["Holiday/notes.txt"]);
});
