import { expect, test } from "@playwright/test";
import { readFileSync, writeFileSync } from "node:fs";
import { fileInput, fixture, storedZip, watchErrors } from "./helpers";

const pdfBytes = Buffer.from("%PDF-1.7\n");

/**
 * Writes a generated test file to the test's output folder. Real paths are
 * needed: Playwright cannot mix paths with buffers, and Chromium hands
 * buffers to the page through blob: URLs that the strict CSP blocks.
 */
function tempFile(name: string, data: Buffer): string {
  const path = test.info().outputPath(name);
  writeFileSync(path, data);
  return path;
}

test("several files switch to batch mode and download as ZIP", async ({ page }) => {
  const errors = watchErrors(page);
  await page.goto("/");
  await fileInput(page).setInputFiles([fixture("gradient.png"), fixture("broken.png")]);
  await expect(page.getByRole("heading", { name: "2 files" })).toBeVisible();

  // The name pattern is checked while typing, with an example.
  const pattern = page.getByLabel("Name pattern");
  const start = page.getByRole("button", { name: "Process 2 files" });
  await pattern.fill("{name}-{size}");
  await expect(page.getByText("Unknown placeholder {size}.")).toBeVisible();
  await expect(start).toBeDisabled();
  await pattern.fill("{name}-{index}");
  await expect(page.getByText("Example: gradient-1.png")).toBeVisible();

  await start.click();
  const rows = page.getByRole("row");
  await expect(rows.filter({ hasText: "gradient" })).toContainText("Done");
  await expect(rows.filter({ hasText: "broken" })).toContainText("Failed");
  await expect(page.getByText("2 of 2 done")).toBeVisible();

  const zip = page.getByRole("link", { name: "Download all as ZIP" });
  const [download] = await Promise.all([page.waitForEvent("download"), zip.click()]);
  expect(download.suggestedFilename()).toMatch(/\.zip$/);
  await expect(page.getByText("Downloaded. The files were deleted from the server.")).toBeVisible();
  expect(errors()).toEqual([]);
});

test("files processed before their upload response arrives still show as done", async ({
  page,
}) => {
  // Hold back the upload responses inside the page, so that the server's
  // events (file done, job done) reach the page first, as happens with
  // small files. (page.route cannot do this: Chromium does not hand file
  // upload bodies to request interception.)
  await page.addInitScript(() => {
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const response = await original(input, init);
      const url = input instanceof Request ? input.url : String(input);
      if (init?.method === "POST" && /\/api\/v1\/jobs\/[^/]+\/files$/.test(url)) {
        await new Promise((resolve) => setTimeout(resolve, 1500));
      }
      return response;
    };
  });
  await page.goto("/");
  await fileInput(page).setInputFiles([fixture("gradient.png"), fixture("broken.png")]);
  await page.getByRole("button", { name: "Process 2 files" }).click();
  const rows = page.getByRole("row");
  await expect(rows.filter({ hasText: "gradient" })).toContainText("Done");
  await expect(rows.filter({ hasText: "broken" })).toContainText("Failed");
  await expect(page.getByText("2 of 2 done")).toBeVisible();
});

test("a batch finishes although its event stream is refused", async ({ page }) => {
  // The first stream asks for a job that does not exist. The server answers
  // with an error, after which the browser does not reconnect on its own.
  await page.addInitScript(() => {
    const Original = window.EventSource;
    let first = true;
    window.EventSource = class extends Original {
      constructor(url: string | URL) {
        super(first ? String(url).replace(/jobs\/[^/]+/, `jobs/${"A".repeat(22)}`) : url);
        first = false;
      }
    };
  });
  await page.goto("/");
  await fileInput(page).setInputFiles([fixture("gradient.png"), fixture("broken.png")]);
  await page.getByRole("button", { name: "Process 2 files" }).click();
  await expect(page.getByText("2 of 2 done")).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  // The download also ends the job: the server limits open jobs per client.
  const zip = page.getByRole("link", { name: "Download all as ZIP" });
  const [download] = await Promise.all([page.waitForEvent("download"), zip.click()]);
  expect(download.suggestedFilename()).toMatch(/\.zip$/);
});

test("a job that disappears from the server ends the batch with a message", async ({ page }) => {
  // The second upload never leaves the page, so the job stays open.
  await page.addInitScript(() => {
    const original = window.fetch.bind(window);
    let uploads = 0;
    window.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      if (init?.method === "POST" && /\/api\/v1\/jobs\/[^/]+\/files$/.test(url) && ++uploads > 1) {
        return new Promise(() => {});
      }
      return original(input, init);
    };
  });
  await page.goto("/");
  await fileInput(page).setInputFiles([fixture("gradient.png"), fixture("broken.png")]);
  const [response] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/api/v1/jobs") && r.status() === 201),
    page.getByRole("button", { name: "Process 2 files" }).click(),
  ]);
  const { job, token } = (await response.json()) as { job: { id: string }; token: string };
  const rows = page.getByRole("row");
  await expect(rows.filter({ hasText: "gradient" })).toContainText("Done");

  await page.request.delete(`/api/v1/jobs/${job.id}`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  await expect(page.getByRole("alert")).toContainText("The server no longer has these files.");
  await expect(rows.filter({ hasText: "broken" })).toContainText("Failed");
  // Nothing is left to cancel or to download.
  await expect(page.getByRole("button", { name: "Cancel all" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: /^Download/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Start over" })).toBeVisible();
});

test("removing files before the start keeps the list in sync", async ({ page }) => {
  await page.goto("/");
  await fileInput(page).setInputFiles([fixture("gradient.png"), fixture("broken.png")]);
  await page.getByRole("button", { name: "Remove broken.png" }).click();
  await expect(page.getByRole("heading", { name: "1 file" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Process 1 file" })).toBeEnabled();
});

test("unsupported files are left out of a selection and listed", async ({ page }) => {
  await page.goto("/");
  await fileInput(page).setInputFiles([
    fixture("gradient.png"),
    fixture("broken.png"),
    tempFile("notes.pdf", pdfBytes),
  ]);
  await expect(page.getByRole("heading", { name: "2 files" })).toBeVisible();
  const notice = page.getByRole("status").filter({ hasText: "left out" });
  await expect(notice).toContainText("1 file was left out because its format is not supported");
  await expect(notice).toContainText("notes.pdf");
  await expect(page.getByRole("row").filter({ hasText: "notes.pdf" })).toHaveCount(0);
  await notice.getByRole("button", { name: "Dismiss notice" }).click();
  await expect(notice).toHaveCount(0);
});

test("a selection beyond the file limit says that files were left out", async ({ page }) => {
  await page.goto("/");
  const response = await page.request.get("/api/v1/capabilities");
  const max = ((await response.json()) as { limits: { maxFilesPerJob: number } }).limits
    .maxFilesPerJob;
  const image = readFileSync(fixture("gradient.png"));
  const files = Array.from({ length: max + 1 }, (_, i) => tempFile(`image-${i}.png`, image));
  await fileInput(page).setInputFiles(files);
  await expect(page.getByRole("heading", { name: `${max} files` })).toBeVisible();
  const notice = page.getByRole("status").filter({ hasText: "Not all files were added" });
  await expect(notice).toContainText(`The limit per batch is ${max}.`);
  await notice.getByRole("button", { name: "Dismiss notice" }).click();
  await expect(notice).toHaveCount(0);
});

test("a selection without supported files stays on the start page", async ({ page }) => {
  await page.goto("/");
  await fileInput(page).setInputFiles([tempFile("notes.pdf", pdfBytes)]);
  await expect(page.getByRole("status").filter({ hasText: "left out" })).toContainText("notes.pdf");
  await expect(page.getByRole("button", { name: "Choose image" })).toBeVisible();
});

test("unsupported entries of a ZIP archive are left out and listed", async ({ page }) => {
  const errors = watchErrors(page);
  await page.goto("/");
  const zip = storedZip([
    { name: "photos/gradient.png", data: readFileSync(fixture("gradient.png")) },
    { name: "photos/notes.pdf", data: pdfBytes },
  ]);
  await fileInput(page).setInputFiles([tempFile("photos.zip", zip)]);
  await page.getByRole("button", { name: /^Process/ }).click();

  const rows = page.getByRole("row");
  await expect(rows.filter({ hasText: "gradient" })).toContainText("Done");
  const notice = page.getByRole("status").filter({ hasText: "left out" });
  await expect(notice).toContainText("notes.pdf");
  await expect(rows.filter({ hasText: "notes.pdf" })).toHaveCount(0);
  expect(errors()).toEqual([]);
});
