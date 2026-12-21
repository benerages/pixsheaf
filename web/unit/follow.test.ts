// Unit tests for following a job when its event stream fails. The stream
// and the API are stand-ins: a browser closes an EventSource for good when
// the server answers with an error, which a test cannot see from outside.
import assert from "node:assert/strict";
import { beforeEach, test, type TestContext } from "node:test";

import { followJob, type Job } from "../src/lib/api/client.ts";

class FakeEventSource extends EventTarget {
  static all: FakeEventSource[] = [];
  readonly url: string;
  closed = false;

  constructor(url: string) {
    super();
    this.url = url;
    FakeEventSource.all.push(this);
  }

  close(): void {
    this.closed = true;
  }

  send(event: string, data: unknown): void {
    this.dispatchEvent(new MessageEvent(event, { data: JSON.stringify(data) }));
  }

  fail(): void {
    this.dispatchEvent(new Event("error"));
  }
}

const handle = { id: "job1", token: "secret" };
const state = (status: Job["status"]): Job => ({
  id: handle.id,
  status,
  expectedFiles: 1,
  createdAt: "2026-01-01T00:00:00Z",
  expiresAt: "2026-01-01T01:00:00Z",
  files: [],
});
const problem = (status: number, code: string, headers = {}) =>
  Response.json({ type: "about:blank", title: code, status, code }, { status, headers });

/** Answers of GET /jobs/job1, in order; the last one repeats. */
let answers: (() => Response)[] = [];
let requests = 0;

/** Follows the job and records what the callbacks report. */
function follow(t: TestContext) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const log: string[] = [];
  const stop = followJob(
    handle,
    (job) => log.push(`job ${job.status}`),
    (file) => log.push(`file ${file.id}`),
    (code, final) => log.push(`error ${code || "none"}${final ? " final" : ""}`),
  );
  t.after(stop);
  /** Lets ms pass in small steps, so that requests can finish between timers. */
  const pass = async (ms: number) => {
    for (let i = 0; i < ms; i += 100) {
      t.mock.timers.tick(100);
      await new Promise((resolve) => setImmediate(resolve));
    }
  };
  return { log, stop, pass };
}

const last = () => FakeEventSource.all.at(-1) as FakeEventSource;

beforeEach(() => {
  FakeEventSource.all = [];
  answers = [];
  requests = 0;
  globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
  globalThis.fetch = (input, init) => {
    assert.equal(input, "/api/v1/jobs/job1");
    assert.deepEqual(init?.headers, { Authorization: "Bearer secret" });
    requests++;
    const answer = answers.length > 1 ? answers.shift() : answers[0];
    return answer ? Promise.resolve(answer()) : Promise.reject(new TypeError("no network"));
  };
});

test("a failed stream is opened again and goes on reporting", async (t) => {
  answers = [() => Response.json(state("processing"))];
  const { log, pass } = follow(t);
  last().fail();
  await pass(1000);
  assert.equal(FakeEventSource.all.length, 2);
  assert.equal(FakeEventSource.all[0]?.closed, true);
  last().send("job", state("done"));
  assert.deepEqual(log, ["job processing", "job done"]);
  assert.equal(last().closed, true);
});

test("a job that finished while the stream was down is reported", async (t) => {
  answers = [() => Response.json(state("done"))];
  const { log, pass } = follow(t);
  last().fail();
  await pass(30_000);
  assert.deepEqual(log, ["job done"]);
  assert.equal(FakeEventSource.all.length, 1);
  assert.equal(requests, 1);
});

test("a job the server no longer has ends with an error", async (t) => {
  answers = [() => problem(404, "not_found")];
  const { log, pass } = follow(t);
  last().fail();
  await pass(30_000);
  assert.deepEqual(log, ["error not_found final"]);
  assert.equal(requests, 1);
});

test("an unreachable server is reported until it answers again", async (t) => {
  const { log, pass } = follow(t);
  last().fail();
  await pass(1000);
  assert.deepEqual(log, [], "a short interruption is not worth a message");
  await pass(30_000);
  assert.deepEqual(log, ["error network"]);
  answers = [() => Response.json(state("processing"))];
  await pass(6000);
  assert.deepEqual(log, ["error network", "error none", "job processing"]);
  assert.equal(FakeEventSource.all.length, 2);
});

test("a server error is retried, not taken as the end of the job", async (t) => {
  answers = [
    () => new Response("Bad Gateway", { status: 502 }),
    () => Response.json(state("done")),
  ];
  const { log, pass } = follow(t);
  last().fail();
  await pass(5000);
  assert.deepEqual(log, ["job done"]);
});

test("Retry-After is respected when requests are limited", async (t) => {
  answers = [
    () => problem(429, "rate_limited", { "Retry-After": "20" }),
    () => Response.json(state("done")),
  ];
  const { log, pass } = follow(t);
  last().fail();
  await pass(19_000);
  assert.equal(requests, 1);
  await pass(3000);
  assert.deepEqual(log, ["job done"]);
});

test("without a working stream the job is polled at a moderate rate", async (t) => {
  answers = [() => Response.json(state("processing"))];
  const { pass } = follow(t);
  for (let i = 0; i < 600; i++) {
    if (!last().closed) {
      last().fail();
    }
    await pass(100);
  }
  // The server allows 300 requests per minute, streams included.
  assert.ok(requests >= 10 && requests <= 20, `${requests} requests in a minute`);
});

test("stopping ends the attempts to reconnect", async (t) => {
  const { log, stop, pass } = follow(t);
  last().fail();
  stop();
  await pass(30_000);
  assert.equal(requests, 0);
  assert.deepEqual(log, []);
});
