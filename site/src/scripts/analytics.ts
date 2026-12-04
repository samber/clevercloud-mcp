export type AnalyticsEvent = "connector_url_copy" | "github_click";

type EventTarget = {
  siteEvents?: unknown;
  onSiteEvent?: unknown;
};

/**
 * Reports a named event to whatever the operator's page scripts set up: it
 * pushes `{ event: name }` onto `window.siteEvents` when that is an array, and
 * calls `window.onSiteEvent(name)` when that is a function. Neither exists
 * unless a page script defines it, so without one the call does nothing.
 * Carries no payload beyond the name, and never throws.
 */
export function trackEvent(
  name: AnalyticsEvent,
  target: object = globalThis,
): void {
  const site = target as EventTarget;
  try {
    if (Array.isArray(site.siteEvents)) site.siteEvents.push({ event: name });
  } catch {
    // A page script replaced the queue with something unusable: skip it.
  }
  try {
    if (typeof site.onSiteEvent === "function") site.onSiteEvent(name);
  } catch {
    // A page script's handler misbehaving must never break the page.
  }
}
