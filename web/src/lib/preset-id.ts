// IDs of custom presets. They are made from the title, which may contain
// anything, while an ID has only a-z, 0-9, and dashes (api/openapi.yaml).
import type { Preset } from "./api/client";

type Named = Pick<Preset, "id" | "title">;

/** A preset id from a title: lowercase letters, digits, and dashes. */
export function slug(title: string): string {
  const s = title
    .normalize("NFKD")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 50);
  return `custom-${s || "preset"}`;
}

/**
 * The ID to store a preset under. Presets are replaced by ID, so this is
 * the ID of a stored preset only if that has the same title, and otherwise
 * a free one: the preset's own if possible, or one made from its title,
 * with a number if several titles give the same ID.
 */
export function presetId(
  preset: Named,
  custom: readonly Named[],
  bundled: readonly Named[],
): string {
  const base = slug(preset.title);
  const numbered = (id: string) =>
    id.startsWith(`${base}-`) && /^\d+$/.test(id.slice(base.length + 1));
  const same = custom.find(
    (p) => p.title === preset.title && (p.id === preset.id || p.id === base || numbered(p.id)),
  );
  if (same) {
    return same.id;
  }
  const taken = new Set([...bundled, ...custom].map((p) => p.id));
  let id = preset.id;
  for (let n = 1; taken.has(id); n++) {
    id = n === 1 ? base : `${base}-${n}`;
  }
  return id;
}
