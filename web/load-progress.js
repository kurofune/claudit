// @ts-check
// The strip that says how far claudit has read the logs a request needs. The
// server loads them on demand: the first page after a start, or a wider date
// range, can wait while it does. app.js runs every api.js request through
// waiting() and passes the event stream's loading events to setLoading(); the
// strip shows while the server is loading and a request has been pending for
// SHOW_AFTER_MS.

const SHOW_AFTER_MS = 600;

/** @typedef {{files: number, total_files: number, bytes: number, total_bytes: number}} Loading */

const GB = 1e9, MB = 1e6;

/** @param {number} done @param {number} total */
function sizeOf(done, total) {
  const [unit, name] = total >= GB ? [GB, 'GB'] : [MB, 'MB'];
  const f = (/** @type {number} */ v) => (v / unit).toFixed(1);
  return `${f(done)} of ${f(total)} ${name}`;
}

// progressView is what the strip shows for a load: null when the server is
// not loading, and the request is slow for another reason.
/** @param {Loading|null|undefined} loading @returns {{text: string, percent: number}|null} */
export function progressView(loading) {
  if (!loading || !loading.total_files) return null;
  const { files, total_files: totalFiles, bytes, total_bytes: total } = loading;
  const percent = total > 0 ? Math.min(100, Math.floor(100 * bytes / total)) : 0;
  const count = `${files.toLocaleString('en-US')} of ${totalFiles.toLocaleString('en-US')} files`;
  return { text: `Reading your logs: ${sizeOf(bytes, total)}, ${count}`, percent };
}

let pending = 0;
let slow = false;
/** @type {Loading|null} */
let loading = null;
/** @type {ReturnType<typeof setTimeout>|undefined} */
let timer;

function paint() {
  const el = document.getElementById('load-progress');
  if (!el) return;
  const view = slow ? progressView(loading) : null;
  el.hidden = !view;
  if (!view) return;
  const text = el.querySelector('.load-progress-text');
  const bar = el.querySelector('.load-progress-bar');
  const fill = /** @type {HTMLElement|null} */ (el.querySelector('.load-progress-fill'));
  if (text) text.textContent = view.text;
  if (bar) bar.setAttribute('aria-valuenow', String(view.percent));
  if (fill) fill.style.width = `${view.percent}%`;
}

/** @param {Loading} now */
export function setLoading(now) {
  loading = now;
  paint();
}

/**
 * waiting answers request, counting it as pending until then.
 * @template T
 * @param {Promise<T>} request
 * @returns {Promise<T>}
 */
export async function waiting(request) {
  if (++pending === 1) timer = setTimeout(() => { slow = true; paint(); }, SHOW_AFTER_MS);
  try {
    return await request;
  } finally {
    if (--pending === 0) {
      clearTimeout(timer);
      slow = false;
      paint();
    }
  }
}
