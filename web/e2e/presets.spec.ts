import { expect, test, type Page } from "@playwright/test";
import { fileInput, fixture } from "./helpers";

async function savePreset(page: Page, title: string): Promise<void> {
  await page.getByRole("button", { name: "Save as preset" }).click();
  await page.getByLabel("Name of the preset").fill(title);
  await page.getByRole("button", { name: "Save", exact: true }).click();
}

test("presets with similar names do not replace each other", async ({ page }) => {
  await page.goto("/");
  await fileInput(page).setInputFiles(fixture("gradient.png"));
  const select = page.getByLabel("Preset", { exact: true });
  const options = select.locator("option");
  await expect(options.filter({ hasText: "Web" })).toHaveCount(1);
  const bundled = await options.count();

  await savePreset(page, "夏");
  await savePreset(page, "冬");
  await expect(select.locator("option:checked")).toHaveText("冬");
  // The same name again updates the preset.
  await savePreset(page, "冬");
  await expect(options).toHaveCount(bundled + 2);

  // An imported file with the ID of another preset.
  const preset = {
    format: "pixsheaf-preset",
    id: "custom-preset",
    title: "秋",
    pipeline: { version: 1, steps: [{ op: "convert", params: { format: "webp" } }] },
  };
  await page.locator('input[type="file"][accept*="json"]').setInputFiles({
    name: "autumn.pixsheaf.json",
    mimeType: "application/json",
    buffer: Buffer.from(JSON.stringify(preset)),
  });
  await expect(select.locator("option:checked")).toHaveText("秋");
  // Wait for the preview, so that its job does not stay on the server.
  await expect(page.getByRole("link", { name: "Download gradient.webp" })).toBeVisible();

  await page.reload();
  await fileInput(page).setInputFiles(fixture("gradient.png"));
  await expect(options).toHaveCount(bundled + 3);
  await expect(options.filter({ hasText: /^(夏|冬|秋)$/ })).toHaveText(["夏", "冬", "秋"]);
  await expect(page.getByRole("link", { name: "Download gradient.png" })).toBeVisible();
});
