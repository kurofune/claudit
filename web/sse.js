// EventSource wrapper for /events plus the silent-auto-reload loop the
// SPA runs against it. The server (internal/serve/events.go) emits one
// frame per snapshot-generation bump:
//   data: {"generation": 42}
// and, while it loads logs a request is waiting for, `loading` events.
//
// First event after page load = "this is the generation you loaded
// against." Stash it so later events can be compared. Any later event
// with a higher generation flags a pending reload; the loop then waits
// for a safe moment to actually run window.location.reload().
//
// Safe moment = decideReload below: not while the tab is hidden, not
// while a <details> is open, not within INTERACTION_IDLE_MS of the
// user's last mouse/keyboard/scroll input. After TOAST_AFTER_MS of
// pile-up we give up deferring and surface the toast instead — a tab
// that's been idle-but-unreloadable for that long is past the point
// where a silent swap is friendlier than asking.

// INTERACTION_IDLE_MS is how long we wait after the user's last input
// event before treating the tab as idle and safe to reload. Short
// enough that a moment of attention away from the keyboard releases
// the deferral; long enough that mid-click / mid-scroll doesn't yank
// the page out from under them.
export const INTERACTION_IDLE_MS = 10_000;

// TOAST_AFTER_MS bounds the pile-up window. If a reload has been
// pending this long with no safe moment in sight, the silent path
// gives up and the toast appears for manual reload.
export const TOAST_AFTER_MS = 5 * 60_000;

// MIN_RELOAD_INTERVAL_MS is the floor between reloads. The corpus
// poller bumps the generation every ~2s while a session writes
// turns; without a floor the dashboard reloads every 2s, which is
// distracting and wastes bandwidth on a tab that's not the focus of
// attention. 15s is calm-but-not-stale for the dashboard surface;
// watch mode (ticker tape) has its own cadence and isn't gated by
// this.
export const MIN_RELOAD_INTERVAL_MS = 15_000;

// RECHECK_INTERVAL_MS is the loop's heartbeat. It drives the "the
// user's interaction is now stale, reload" and "we've been pending
// long enough, show the toast" transitions, which would otherwise
// only fire on a fresh DOM event.
const RECHECK_INTERVAL_MS = 2_000;

// decideReload is the pure decision the auto-reload loop consults on
// every tick. Pure so jstest can pin every branch without a DOM.
//
// Verbs: 'reload' fires window.location.reload(); 'toast' switches
// the toast on and stops the loop; 'defer' waits for the next tick.
export function decideReload(state) {
  if (state.pendingSince == null) return 'defer';
  const stalenessMs = state.now - state.pendingSince;
  if (stalenessMs >= TOAST_AFTER_MS) return 'toast';
  if (state.isHidden) return 'defer';
  if (state.anyDetailsOpen) return 'defer';
  if (state.lastInteractionAt != null &&
      state.now - state.lastInteractionAt < INTERACTION_IDLE_MS) {
    return 'defer';
  }
  // Reload floor: the page must have been on screen at least
  // MIN_RELOAD_INTERVAL_MS before we replace it. Null pageLoadedAt
  // means "no floor" — used by tests that don't care about throttle.
  if (state.pageLoadedAt != null &&
      state.now - state.pageLoadedAt < MIN_RELOAD_INTERVAL_MS) {
    return 'defer';
  }
  return 'reload';
}

// liveHandler lets a view opt OUT of the full-page reload and instead
// patch itself in place on each generation bump. The Agents tab registers
// one while it's active (see view-agents.js) so a live session streams in
// without the jarring reload — scroll position, open panels, and ticking
// timers all survive. When no handler is set (every other view), the
// classic decideReload path below runs unchanged.
let liveHandler = null;
// liveStale is true when a bump reached the in-place path while the tab
// was hidden and the handler has not run since.
let liveStale = false;

// setLiveHandler installs the in-place updater for the active view.
export function setLiveHandler(fn) { liveHandler = fn; liveStale = false; }

// clearLiveHandler removes the updater (call when leaving the view). With
// no argument it always clears; with one it clears only if it still owns
// the slot, so a stale view can't unregister its successor.
export function clearLiveHandler(fn) {
  if (!fn || liveHandler === fn) { liveHandler = null; liveStale = false; }
}

// deferLive leaves the active view stale when it put off work because the
// tab is hidden: the next 'visible' event runs its handler once.
export function deferLive() { if (liveHandler) liveStale = true; }

// decideLive is the in-place path's pure decision: whether the live
// handler runs now, and whether the view is left stale. A hidden tab does
// no work on a 'bump' (a new generation), only marks itself stale; the
// 'visible' event (the tab shown again) runs the handler once when a bump
// arrived while it was hidden, and not at all otherwise.
/**
 * @param {{hidden: boolean, stale: boolean}} state
 * @param {'bump'|'visible'} event
 * @returns {{run: boolean, stale: boolean}}
 */
export function decideLive({ hidden, stale }, event) {
  if (event === 'bump') return hidden ? { run: false, stale: true } : { run: true, stale: false };
  if (!hidden && stale) return { run: true, stale: false };
  return { run: false, stale };
}

// start opens the EventSource and wires up the silent-auto-reload
// loop. Returns the EventSource so the caller can close it if needed.
// toastEl/btnEl may be null — if so, no toast fallback (the loop
// keeps deferring forever, which is fine for environments without
// the markup, e.g. older shells). onLoading receives how far the server's
// load of older logs has come.
export function start({ toastEl = null, btnEl = null, onLoading = null } = {}) {
  let loadedGeneration = null;
  let pendingSince = null;
  let lastInteractionAt = null;
  const pageLoadedAt = Date.now();

  const showToast = () => {
    if (!toastEl) return;
    toastEl.hidden = false;
    toastEl.classList.add('is-visible');
  };

  if (btnEl) {
    btnEl.addEventListener('click', () => window.location.reload());
  }

  // Track user input so we don't reload mid-action. passive=true
  // because we never preventDefault — keeps these listeners off the
  // hot path for scroll performance.
  const markInteraction = () => { lastInteractionAt = Date.now(); };
  ['mousemove', 'keydown', 'wheel', 'touchstart'].forEach(ev => {
    window.addEventListener(ev, markInteraction, { passive: true });
  });
  // Scroll fires on the document for most browsers; listen there too.
  document.addEventListener('scroll', markInteraction, { passive: true, capture: true });

  const anyDetailsOpen = () => {
    // Querying every tick is fine — the SPA's DOM is small and this
    // only runs on RECHECK_INTERVAL_MS / event boundaries.
    const list = document.querySelectorAll('details[open]');
    return list.length > 0;
  };

  let timerId = null;
  const tick = () => {
    const verb = decideReload({
      pendingSince,
      lastInteractionAt,
      anyDetailsOpen: anyDetailsOpen(),
      isHidden: document.hidden,
      pageLoadedAt,
      now: Date.now(),
    });
    if (verb === 'reload') {
      window.location.reload();
      return; // page is unloading; no point scheduling another tick
    }
    if (verb === 'toast') {
      showToast();
      // Stop the loop — the user is now in control. We don't clear
      // pendingSince so a subsequent SSE event still has somewhere to
      // attribute itself, but the toast stays up until reload.
      if (timerId != null) { clearInterval(timerId); timerId = null; }
      return;
    }
    // defer: next tick will re-check.
  };

  const armLoop = () => {
    if (timerId != null) return;
    timerId = setInterval(tick, RECHECK_INTERVAL_MS);
  };

  // live runs the in-place handler for event as decideLive says, with the
  // newest generation seen. False when no view has one.
  let liveGeneration = null;
  /** @param {'bump'|'visible'} event */
  const live = (event) => {
    if (!liveHandler) return false;
    const d = decideLive({ hidden: document.hidden, stale: liveStale }, event);
    liveStale = d.stale;
    if (d.run) {
      try { liveHandler(liveGeneration); } catch { /* a render error must not kill the stream */ }
    }
    return true;
  };

  // Re-check immediately when conditions that gate the reload change.
  // visibilitychange handles tab focus/blur, and runs a live view that a
  // bump left stale while hidden; toggle (bubbles from any <details>)
  // handles open/close.
  document.addEventListener('visibilitychange', () => { live('visible'); tick(); });
  document.addEventListener('toggle', tick, true);

  const es = new EventSource('/events');
  if (onLoading) {
    es.addEventListener('loading', (e) => {
      try { onLoading(JSON.parse(e.data)); } catch { /* a bad frame changes nothing */ }
    });
  }
  es.addEventListener('message', (e) => {
    let payload;
    try { payload = JSON.parse(e.data); }
    catch { return; }
    const gen = payload && payload.generation;
    // 0 is the server before its first load: nothing here was built from it.
    if (typeof gen !== 'number' || gen === 0) return;
    if (loadedGeneration === null) {
      loadedGeneration = gen;
      return;
    }
    if (gen > loadedGeneration) {
      // In-place path: the active view patches itself instead of reloading
      // — or, hidden, only marks itself stale. Mark this generation
      // consumed and hand off — no pending/toast.
      if (liveHandler) {
        loadedGeneration = liveGeneration = gen;
        live('bump');
        return;
      }
      // Track the OLDEST pending generation so the pile-up timer
      // measures from first-signal, not latest-signal. Later bumps
      // (gen 43 → 44 → 45) all collapse into "there's something new."
      if (pendingSince == null) pendingSince = Date.now();
      armLoop();
      tick();
    }
  });
  return es;
}
