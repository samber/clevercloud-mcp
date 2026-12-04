import assert from "node:assert/strict";
import test from "node:test";
import { trackEvent } from "./analytics.ts";

test("trackEvent pushes the event on an existing siteEvents queue", () => {
  const target = { siteEvents: [{ event: "start" }] };
  trackEvent("connector_url_copy", target);
  assert.deepEqual(target.siteEvents, [
    { event: "start" },
    { event: "connector_url_copy" },
  ]);
});

test("trackEvent creates no queue when none is defined", () => {
  const target: { siteEvents?: unknown } = {};
  trackEvent("github_click", target);
  assert.equal(target.siteEvents, undefined);
});

test("trackEvent calls onSiteEvent with the name when defined", () => {
  const seen: string[] = [];
  trackEvent("github_click", {
    onSiteEvent: (name: string) => seen.push(name),
  });
  assert.deepEqual(seen, ["github_click"]);
});

test("trackEvent does not throw when onSiteEvent throws", () => {
  const onSiteEvent = () => {
    throw new Error("handler broken");
  };
  assert.doesNotThrow(() => trackEvent("github_click", { onSiteEvent }));
});

test("trackEvent does not throw when the queue is unusable", () => {
  const siteEvents: unknown = Object.freeze([]);
  assert.doesNotThrow(() => trackEvent("github_click", { siteEvents }));
});

test("trackEvent with nothing defined starts no request and does nothing", () => {
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = (() => {
    requests += 1;
    return Promise.reject(new Error("no request expected"));
  }) as typeof fetch;
  try {
    trackEvent("github_click", {});
  } finally {
    globalThis.fetch = originalFetch;
  }
  assert.equal(requests, 0);
});
