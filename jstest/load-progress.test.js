import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { installDOM } from './helpers/mini-dom.js';
import { WEB } from './helpers/module-graph.js';
import { progressView, setLoading, waiting } from '../web/load-progress.js';

const loading = (o = {}) => ({ files: 1200, total_files: 4310, bytes: 12.34e9, total_bytes: 82e9, ...o });

test('progressView names what is read and how far', () => {
  assert.deepEqual(progressView(loading()),
    { text: 'Reading your logs: 12.3 of 82.0 GB, 1,200 of 4,310 files', percent: 15 });
  assert.deepEqual(progressView(loading({ files: 0, total_files: 2, bytes: 0, total_bytes: 5.5e6 })),
    { text: 'Reading your logs: 0.0 of 5.5 MB, 0 of 2 files', percent: 0 });
});
test('progressView is null when the server is not loading', () => {
  assert.equal(progressView({ files: 0, total_files: 0, bytes: 0, total_bytes: 0 }), null);
  assert.equal(progressView(undefined), null);
});

// mount puts index.html's own strip on the page.
function mount(t) {
  const dom = installDOM({ hash: '#overview' });
  const html = readFileSync(join(WEB, 'index.html'), 'utf8');
  const start = html.indexOf('<div class="load-progress"');
  dom.document.body.innerHTML = html.slice(start, html.indexOf('<section', start));
  t.mock.timers.enable({ apis: ['setTimeout'] });
  return dom.document.getElementById('load-progress');
}
const DONE = { files: 0, total_files: 0, bytes: 0, total_bytes: 0 };

test('a slow request shows the strip until the last one answers, even with an error', async t => {
  const strip = mount(t);
  let answer, fail;
  const a = waiting(new Promise(r => { answer = r; }));
  const b = waiting(new Promise((_, r) => { fail = r; }));
  setLoading(loading({ bytes: 0 }));
  assert.equal(strip.hidden, true, 'not in the first moments');
  t.mock.timers.tick(600);
  assert.equal(strip.hidden, false);
  setLoading(loading());
  assert.match(strip.textContent, /12\.3 of 82\.0 GB/);
  assert.equal(strip.querySelector('[role="progressbar"]').getAttribute('aria-valuenow'), '15');

  answer('one');
  assert.equal(await a, 'one');
  assert.equal(strip.hidden, false);
  fail(new Error('gone'));
  await assert.rejects(b, /gone/);
  assert.equal(strip.hidden, true);
  setLoading(DONE);
});

test('the strip goes when the load ends, and a load nobody waits for shows none', async t => {
  const strip = mount(t);
  setLoading(loading());
  t.mock.timers.tick(5000);
  assert.equal(strip.hidden, true);
  let answer;
  const a = waiting(new Promise(r => { answer = r; }));
  t.mock.timers.tick(600);
  assert.equal(strip.hidden, false);
  setLoading(DONE);
  assert.equal(strip.hidden, true);
  answer();
  await a;
});
