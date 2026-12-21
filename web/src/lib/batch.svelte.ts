// Batch mode: one job for all selected files. Uploads run a few at a time;
// progress comes from Server-Sent Events. Archives are unpacked on the
// server, and their images appear as new files of the job.
import {
  ApiError,
  cancelFile,
  closeJob,
  createJob,
  deleteJob,
  downloadUrl,
  followJob,
  uploadFile,
  type Job,
  type JobFile,
  type JobHandle,
  type Naming,
  type Pipeline,
} from "./api/client";
import { SvelteMap } from "svelte/reactivity";
import type { PickedFile } from "./files";

const parallelUploads = 3;

/**
 * Error codes of archive entries that are simply not images this server
 * accepts (a PDF in a ZIP, for example). Such entries are left out of the
 * list and named in a notice instead of showing up as failed files; the
 * report in the ZIP download still lists them.
 */
const unsupportedEntryCodes = new Set(["unsupported_format", "format_disabled"]);

export interface Row {
  key: string;
  name: string;
  /** Local file before upload; null for files from an archive. */
  local: PickedFile | null;
  bytes: number;
  status: "waiting" | "uploading" | JobFile["status"];
  file: JobFile | null;
  /** Set when the result was downloaded on its own. */
  downloaded: boolean;
  error: string;
}

export class Batch {
  rows = $state<Row[]>([]);
  job = $state<JobHandle | null>(null);
  jobStatus = $state<Job["status"] | "">("");
  zipDownloaded = $state(false);
  error = $state("");
  /** True while the job is being created, before `started` turns true. */
  starting = $state(false);
  /**
   * Archive entries left out because their format is not supported.
   * Dismissed entries stay, so that later job updates do not bring them back.
   */
  private removedEntries = $state<{ id: string; name: string; dismissed: boolean }[]>([]);

  private stop: (() => void) | null = null;
  private controller: AbortController | null = null;
  /**
   * Events for uploaded files whose upload response has not arrived yet.
   * A small file can be processed, and the job finish, before the browser
   * receives the response; without this, the response's older status
   * ("queued") would overwrite "done" after the event stream has closed.
   */
  private early = new SvelteMap<string, JobFile>();

  setFiles(files: PickedFile[]): void {
    this.reset();
    this.rows = files.map((f, i) => ({
      key: `local-${i}`,
      name: f.path,
      local: f,
      bytes: f.file.size,
      status: "waiting",
      file: null,
      downloaded: false,
      error: "",
    }));
  }

  get started(): boolean {
    return this.job !== null;
  }

  /** Files that are images (archives are containers, not results). */
  get images(): Row[] {
    return this.rows.filter((r) =>
      r.file ? r.file.kind !== "archive" : !r.local?.path.toLowerCase().endsWith(".zip"),
    );
  }

  get finished(): number {
    return this.images.filter((r) => ["done", "failed", "canceled"].includes(r.status)).length;
  }

  get hasArchives(): boolean {
    return this.rows.some(
      (r) => r.file?.kind === "archive" || r.local?.path.toLowerCase().endsWith(".zip"),
    );
  }

  async start(pipeline: Pipeline, naming: Naming): Promise<void> {
    const local = this.rows.filter((r) => r.local);
    // A second click while the job is being created would create a second
    // job and upload every file twice.
    if (local.length === 0 || this.starting || this.job) {
      return;
    }
    this.error = "";
    const controller = new AbortController();
    this.controller = controller;
    this.starting = true;
    try {
      let job: JobHandle;
      try {
        job = await createJob(pipeline, local.length, naming, controller.signal);
      } finally {
        if (this.controller === controller) {
          this.starting = false;
        }
      }
      this.job = job;
      this.stop = followJob(
        job,
        (state) => this.onJob(state),
        (file) => this.onFile(file),
        (code, final) => this.onFollowError(code, final),
      );
      let next = 0;
      let uploadSucceeded = 0;
      let uploadFailed = 0;
      const worker = async () => {
        while (next < local.length) {
          const row = local[next++];
          if (!row?.local) {
            continue;
          }
          this.update(row.key, { status: "uploading" });
          try {
            const uploaded = await uploadFile(
              job,
              row.local.file,
              row.local.path,
              controller.signal,
            );
            uploadSucceeded++;
            // An event is never older than the upload response.
            const file = this.early.get(uploaded.id) ?? uploaded;
            this.early.delete(uploaded.id);
            this.update(row.key, {
              key: file.id,
              file,
              status: file.status,
              error: file.error?.code ?? "",
            });
          } catch (err) {
            if (controller.signal.aborted) {
              return;
            }
            uploadFailed++;
            this.update(row.key, {
              status: "failed",
              error: err instanceof ApiError ? err.code : "network",
            });
          }
        }
      };
      await Promise.all(Array.from({ length: parallelUploads }, worker));
      if (!controller.signal.aborted && uploadFailed > 0) {
        if (uploadSucceeded === 0) {
          this.stop?.();
          await deleteJob(job);
          this.jobStatus = "done";
        } else {
          // Some uploads failed, so the job would otherwise stay open
          // waiting for expectedFiles and block the ZIP download.
          try {
            this.onJob(await closeJob(job, controller.signal));
          } catch {
            // Best effort: the job may already have closed or been canceled.
          }
        }
      }
    } catch (err) {
      if (!controller.signal.aborted) {
        this.error = err instanceof ApiError ? err.code : "network";
      }
    }
  }

  private update(key: string, patch: Partial<Row>): void {
    this.rows = this.rows.map((r) => (r.key === key ? { ...r, ...patch } : r));
  }

  private onJob(state: Job): void {
    this.jobStatus = state.status;
    for (const file of state.files) {
      this.onFile(file);
    }
  }

  private onFollowError(code: string, final: boolean): void {
    this.error = code;
    if (!final) {
      return;
    }
    // The job is gone, and its files and results with it.
    this.controller?.abort();
    this.rows = this.rows.map((r) =>
      ["done", "failed", "canceled"].includes(r.status) ? r : { ...r, status: "failed" },
    );
    this.jobStatus = "canceled";
  }

  private onFile(file: JobFile): void {
    const existing = this.rows.find((r) => r.key === file.id);
    if (existing) {
      this.update(file.id, { file, status: file.status, error: file.error?.code ?? "" });
      return;
    }
    if (!file.archiveId) {
      // An uploaded file whose upload response is still on its way.
      this.early.set(file.id, file);
      return;
    }
    if (file.status === "failed" && unsupportedEntryCodes.has(file.error?.code ?? "")) {
      if (!this.removedEntries.some((r) => r.id === file.id)) {
        this.removedEntries = [
          ...this.removedEntries,
          { id: file.id, name: file.source ?? "", dismissed: false },
        ];
      }
      return;
    }
    // An image unpacked from an archive.
    this.rows = [
      ...this.rows,
      {
        key: file.id,
        name: file.source ?? "",
        local: null,
        bytes: file.input?.bytes ?? 0,
        status: file.status,
        file,
        downloaded: false,
        error: file.error?.code ?? "",
      },
    ];
  }

  /** Names of the archive entries left out, for the notice. */
  get removed(): string[] {
    return this.removedEntries.filter((r) => !r.dismissed).map((r) => r.name);
  }

  dismissRemoved(): void {
    this.removedEntries = this.removedEntries.map((r) => ({ ...r, dismissed: true }));
  }

  archiveName(file: JobFile | null): string {
    if (!file?.archiveId) {
      return "";
    }
    return this.rows.find((r) => r.key === file.archiveId)?.name ?? "";
  }

  fileUrl(row: Row): string {
    return this.job && row.file ? downloadUrl(this.job, row.file.id) : "";
  }

  zipUrl(): string {
    return this.job ? downloadUrl(this.job) : "";
  }

  markDownloaded(key: string): void {
    this.update(key, { downloaded: true });
  }

  async cancel(row: Row): Promise<void> {
    if (this.job && row.file) {
      try {
        await cancelFile(this.job, row.file.id);
        this.update(row.key, { status: "canceled" });
      } catch {
        // The file may have finished in the meantime.
      }
    }
  }

  async cancelAll(): Promise<void> {
    this.controller?.abort();
    // First, or the end of the job would look like a failure.
    this.stop?.();
    if (this.job) {
      await deleteJob(this.job);
    }
    this.rows = this.rows.map((r) =>
      ["done", "failed"].includes(r.status) ? r : { ...r, status: "canceled" },
    );
    this.jobStatus = "canceled";
    this.error = "";
  }

  reset(): void {
    this.controller?.abort();
    this.stop?.();
    if (this.job && !this.zipDownloaded) {
      void deleteJob(this.job);
    }
    this.job = null;
    this.starting = false;
    this.jobStatus = "";
    this.zipDownloaded = false;
    this.rows = [];
    this.error = "";
    this.removedEntries = [];
    this.early.clear();
  }
}
