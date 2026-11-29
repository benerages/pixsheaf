import { expect, test } from "@playwright/test";

test("footer shows the server version and links to the repository", async ({ page }) => {
  await page.goto("/");
  const footer = page.getByRole("contentinfo");
  await expect(footer).toContainText(/Version (v\d+\.\d+\.\d+|dev)/);
  const link = footer.getByRole("link", { name: "Source code on GitHub (opens in a new tab)" });
  await expect(link).toHaveAttribute("href", "https://github.com/benerages/pixsheaf");
  await expect(link).toHaveAttribute("rel", "noopener noreferrer");
  const coffee = footer.getByRole("link", { name: "Buy me a coffee (opens in a new tab)" });
  await expect(coffee).toHaveAttribute("href", "https://buymeacoffee.com/benerages");
  await expect(coffee).toHaveAttribute("rel", "noopener noreferrer");
  // The button image is served by Pixsheaf itself and actually loads.
  const button = coffee.getByRole("img");
  await expect(button).toHaveAttribute("src", "/bmc-button.webp");
  await expect.poll(() => button.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBe(545);
});
