// Typed client for the Pixsheaf API (api/openapi.yaml). The UI uses this
// API exclusively. The job token is kept in memory only; the server also
// sets it as a cookie for the job's path, which plain links and
// EventSource use for downloads and events (ADR 0019).
import type { components } from "./schema";

export type Schemas = components["schemas"];
export type Pipeline = Schemas["Pipeline"];
export type Job = Schemas["Job"];
export type JobFile = Schemas["JobFile"];
export type Capabilities = Schemas["Capabilities"];
export type Preset = Schemas["Preset"];
export type Naming = Schemas["Naming"];
export type Problem = Schemas["Problem"];

const base = "/api/v1";

/** An error response from the API (RFC 9457). */
export class ApiError extends Error {
  readonly status: number;
  readonly problem: Problem | null;
  readonly retryAfter: number | null;

  constructor(status: number, problem: Problem | null, retryAfter: number | null) {
    super(problem?.detail ?? problem?.title ?? `HTTP ${status}`);
    this.status = status;
    this.problem = problem;
    this.retryAfter = retryAfter;
  }

  get code(): string {
    return this.problem?.code ?? "unknown";
  }
}

async function check(res: Response): Promise<Response> {
  if (res.ok) {
    return res;
  }
  let problem: Problem | null = null;
  try {
    problem = (await res.json()) as Problem;
  } catch {
    // Not a problem document.
  }
  const retry = Number(res.headers.get("Retry-After"));
  throw new ApiError(res.status, problem, Number.isFinite(retry) && retry > 0 ? retry : null);
}

export async function getCapabilities(): Promise<Capabilities> {
  return (await (await check(await fetch(`${base}/capabilities`))).json()) as Capabilities;
}

export async function getPresets(): Promise<Preset[]> {
  const res = await check(await fetch(`${base}/presets`));
  const body = (await res.json()) as { presets: Preset[] };
  return body.presets;
}

/** A job with its token, as returned by createJob. */
export interface JobHandle {
  id: string;
  token: string;
}

export async function createJob(
  pipeline: Pipeline,
  expectedFiles: number,
  naming?: Naming,
  signal?: AbortSignal,
): Promise<JobHandle> {
  const res = await check(
    await fetch(`${base}/jobs`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ pipeline, expectedFiles, naming }),
      signal,
    }),
  );
  const body = (await res.json()) as Schemas["JobCreated"];
  return { id: body.job.id, token: body.token };
}

function auth(job: JobHandle): HeadersInit {
  return { Authorization: `Bearer ${job.token}` };
}

export async function getJob(job: JobHandle, signal?: AbortSignal): Promise<Job> {
  const res = await check(await fetch(`${base}/jobs/${job.id}`, { headers: auth(job), signal }));
  return (await res.json()) as Job;
}

export async function deleteJob(job: JobHandle): Promise<void> {
  try {
    await fetch(`${base}/jobs/${job.id}`, { method: "DELETE", headers: auth(job) });
  } catch {
    // Best effort: the job expires on the server anyway.
  }
}

export async function closeJob(job: JobHandle, signal?: AbortSignal): Promise<Job> {
  const res = await check(
    await fetch(`${base}/jobs/${job.id}/close`, { method: "POST", headers: auth(job), signal }),
  );
  return (await res.json()) as Job;
}

export async function cancelFile(job: JobHandle, fileId: string): Promise<void> {
  await check(
    await fetch(`${base}/jobs/${job.id}/files/${fileId}`, { method: "DELETE", headers: auth(job) }),
  );
}

/**
 * Uploads one file. name may contain a folder path (folder uploads). The
 * upload is retried while the server answers 503 (queue or storage full).
 */
export async function uploadFile(
  job: JobHandle,
  file: Blob,
  name: string,
  signal?: AbortSignal,
): Promise<JobFile> {
  for (;;) {
    const form = new FormData();
    form.append("file", file, name);
    const res = await fetch(`${base}/jobs/${job.id}/files`, {
      method: "POST",
      headers: auth(job),
      body: form,
      signal,
    });
    if (res.status === 503) {
      const wait = Number(res.headers.get("Retry-After")) || 2;
      await sleep(wait * 1000, signal);
      continue;
    }
    return (await (await check(res)).json()) as JobFile;
  }
}

/** Waits until the job is done or canceled, reporting every change. */
export async function waitForJob(
  job: JobHandle,
  onChange: (job: Job) => void,
  signal?: AbortSignal,
): Promise<Job> {
  // Short polling is simple and robust for one file; batches use events.
  let delay = 150;
  for (;;) {
    const state = await getJob(job, signal);
    onChange(state);
    if (state.status === "done" || state.status === "canceled") {
      return state;
    }
    await sleep(delay, signal);
    delay = Math.min(delay * 1.5, 1000);
  }
}

/** Pauses between attempts to reach a job whose event stream failed. */
const firstRetry = 500;
const maxRetry = 5000;
/** Failed requests in a row before the user is told. */
const quietFailures = 3;

/**
 * Follows a job with Server-Sent Events (the job cookie authorizes the
 * request). Returns a function that ends it.
 *
 * A browser reconnects a stream after a network error, but gives up when
 * the server or a proxy answers with an error, and does not say which it
 * was. So after any failure the job itself is requested, until the server
 * answers; then the stream is opened again unless the job is over. Where
 * streams do not work at all, this amounts to polling.
 *
 * onError gets the code of a failure: final is true when the job is lost and
 * nothing more follows. Otherwise the attempts go on, and an empty code
 * reports that the server answers again.
 */
export function followJob(
  job: JobHandle,
  onJob: (job: Job) => void,
  onFile: (file: JobFile) => void,
  onError: (code: string, final: boolean) => void,
): () => void {
  const controller = new AbortController();
  const { signal } = controller;
  let source: EventSource | null = null;
  let retry = firstRetry;

  const stop = () => {
    controller.abort();
    source?.close();
  };
  const update = (state: Job) => {
    if (state.status === "done" || state.status === "canceled") {
      stop();
    }
    onJob(state);
  };
  const open = () => {
    const stream = new EventSource(`${base}/jobs/${job.id}/events`);
    source = stream;
    stream.addEventListener("job", (e) => {
      retry = firstRetry;
      update(JSON.parse((e as MessageEvent<string>).data) as Job);
    });
    stream.addEventListener("file", (e) => {
      retry = firstRetry;
      onFile(JSON.parse((e as MessageEvent<string>).data) as JobFile);
    });
    stream.addEventListener("error", () => {
      stream.close();
      void recover();
    });
  };
  const recover = async () => {
    let failures = 0;
    let wait = 0;
    while (!signal.aborted) {
      try {
        await sleep(Math.max(retry, wait), signal);
        retry = Math.min(retry * 2, maxRetry);
        const state = await getJob(job, signal);
        if (failures >= quietFailures) {
          onError("", false);
        }
        update(state);
        if (!signal.aborted) {
          open();
        }
        return;
      } catch (err) {
        if (signal.aborted) {
          return;
        }
        const code = err instanceof ApiError ? err.code : "network";
        if (err instanceof ApiError && isFinal(err.status)) {
          stop();
          onError(code, true);
          return;
        }
        wait = err instanceof ApiError ? (err.retryAfter ?? 0) * 1000 : 0;
        if (++failures === quietFailures) {
          onError(code === "unknown" ? "network" : code, false);
        }
      }
    }
  };
  open();
  return stop;
}

/** Whether repeating a request that got this status is pointless. */
function isFinal(status: number): boolean {
  return status >= 400 && status < 500 && status !== 408 && status !== 429;
}

/** Downloads the result of a one-file job as a blob (one time). */
export async function downloadResult(job: JobHandle, signal?: AbortSignal): Promise<Blob> {
  const res = await check(
    await fetch(`${base}/jobs/${job.id}/download`, { headers: auth(job), signal }),
  );
  return res.blob();
}

/** URL of a one-time download that the job cookie authorizes. */
export function downloadUrl(job: JobHandle, fileId?: string): string {
  return fileId
    ? `${base}/jobs/${job.id}/files/${fileId}/download`
    : `${base}/jobs/${job.id}/download`;
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(signal.reason);
      },
      { once: true },
    );
  });
}
