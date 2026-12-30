// The set-up page: which lines are ticked, the two things to copy, the Health history on its way, the last sync.
'use strict';

const $ = (id) => document.getElementById(id);
const steps = [...document.querySelectorAll('.step')];
const PIECE = 20 * 1024 * 1024;

// ---- the place is kept on the iPhone alone: the ids of the ticked lines, the steps done, the one open

const KEPT = 'set-up';
const kept = (() => {
  try {
    return JSON.parse(localStorage.getItem(KEPT));
  } catch {
    return null;
  }
})();
const place = kept || { ticks: [], done: [], open: 'step-1' };
const keep = () => {
  try {
    localStorage.setItem(KEPT, JSON.stringify(place));
  } catch {}
};
let sent = false; // the server has the whole history, whatever the page still knows
const isDone = (step) => place.done.includes(step.id) || (step.id === 'step-1' && sent);
const linesOf = (step) => [...step.querySelectorAll('li > label > input')];

let lastSync; // undefined until the server has said, null where there is none

// Syncs start with the apps, so a night without one is usual; a whole day may mean something is wrong.
const stale = () => !!lastSync && Date.now() - lastSync > 24 * 60 * 60 * 1000;

// What the page starts with, for when nothing else is true any more.
const START = [$('headline').textContent, $('intro').textContent];

function draw() {
  // Safari forgets a page's own notes after a week, but the syncs show that the set-up was done.
  const forgotten = !place.done.length && !place.ticks.length && lastSync;
  const next = forgotten ? null : steps.find((step) => !isDone(step));
  for (const step of steps) {
    const open = step.id === place.open;
    step.classList.toggle('done', isDone(step));
    step.classList.toggle('now', step === next);
    step.querySelector('h2 button').setAttribute('aria-expanded', open);
    step.querySelector('.body').hidden = !open;
    const lines = linesOf(step);
    const here = step.id === 'step-1' && sent ? null : lines.find((line) => !line.checked);
    for (const line of lines) line.closest('li').classList.toggle('here', line === here && !isDone(step));
    step.querySelector('.next').classList.toggle('full', !here && !forgotten);
  }
  steps.forEach((step, i) => {
    $('dots').children[i].className = isDone(step) ? 'y' : step === next ? 'now' : '';
  });
  const count = steps.filter(isDone).length;
  $('dots').setAttribute('aria-label', `${count} of 5 steps done`);
  $('dots').hidden = count === 5 || !!forgotten;
  if (stale()) {
    $('headline').textContent = 'No sync for over a day';
    $('intro').textContent = `Last sync: ${when(lastSync)}. A sync starts when you open or close Claude, Claude Duet or Health. If none does, run the Shortcut Health Sync by hand, and check that its automations are switched on.`;
  } else if (count === 5 && !lastSync) {
    if (lastSync === null) {
      $('headline').textContent = 'Waiting for the first sync';
      $('intro').textContent = 'All five steps are marked, but nothing has arrived yet. Run the Shortcut Health Sync by hand.';
    }
  } else if (count === 5 || forgotten) {
    $('headline').textContent = count === 5 ? 'All set' : 'Your Health data is syncing';
    $('intro').textContent = 'Ask Claude about your Health data, or tell it what to add. Each step stays here if you need it again.';
  } else if (count) {
    $('headline').textContent = 'Connect Health to Claude';
    $('intro').textContent = `${count} of 5 steps done. Your place is kept.`;
  } else {
    [$('headline').textContent, $('intro').textContent] = START;
  }
}

function open(id, scroll) {
  place.open = id;
  keep();
  draw();
  if (scroll && id) $(id).scrollIntoView({ behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
}

function tick(id, on = true) {
  $(id).checked = on;
  place.ticks = place.ticks.filter((other) => other !== id);
  if (on) place.ticks.push(id);
}

for (const step of steps) {
  step.querySelector('h2 button').onclick = () => open(place.open === step.id ? null : step.id, place.open !== step.id);
  step.querySelector('.next').onclick = () => {
    if (!place.done.includes(step.id)) place.done.push(step.id);
    const next = steps.find((other) => !isDone(other));
    open(next ? next.id : null, !!next);
    if (!next) scrollTo({ top: 0, behavior: 'smooth' });
  };
}
const chips = [...document.querySelectorAll('.chips input')];
for (const box of document.querySelectorAll('input[type=checkbox]')) {
  box.checked = place.ticks.includes(box.id);
  box.onchange = () => {
    tick(box.id, box.checked);
    // The rows to switch on and the line above them say the same thing.
    if (chips.includes(box)) tick('on', chips.every((chip) => chip.checked));
    if (box.id === 'on') for (const chip of chips) tick(chip.id, box.checked);
    keep();
    draw();
  };
}
// A row added since the line was ticked is not yet switched on.
tick('on', chips.every((chip) => chip.checked));

// ---- to copy

function said(button, words) {
  const label = button.querySelector('span');
  button.dataset.words ||= label.textContent;
  label.textContent = words;
  button.classList.add('said');
  clearTimeout(button.timer);
  button.timer = setTimeout(() => {
    label.textContent = button.dataset.words;
    button.classList.remove('said');
  }, 2500);
}

async function copy(button, wrong, text) {
  wrong.hidden = true;
  try {
    // Safari copies what is still on its way only as a promise handed over within the tap itself.
    await navigator.clipboard.write([new ClipboardItem({ 'text/plain': text() })]);
    said(button, 'Copied');
    tick(button.dataset.ticks);
    keep();
    draw();
  } catch {
    wrong.hidden = false;
  }
}

$('copy-code').onclick = () =>
  copy($('copy-code'), $('code-wrong'), async () => {
    const answer = await fetch('/setup/code', { cache: 'no-store', redirect: 'error' });
    if (!answer.ok) throw new Error('no code');
    return new Blob([(await answer.text()).trim()], { type: 'text/plain' });
  });
$('copy-address').onclick = () =>
  copy($('copy-address'), $('address-wrong'), async () => new Blob([$('mcp').textContent], { type: 'text/plain' }));
$('get-shortcut').addEventListener('click', () => {
  tick('get');
  keep();
  draw();
});
if (document.body.dataset.shortcut === 'missing') {
  $('copy-code').disabled = true;
  $('get-shortcut').setAttribute('aria-disabled', 'true');
  $('get-shortcut').removeAttribute('href');
}

// ---- words

const clock = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' });
const dayMonth = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'long' });
const fullDay = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'long', year: 'numeric' });
const whole = new Intl.NumberFormat('en-GB');
function when(date) {
  const midnight = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
  const days = Math.round((midnight(new Date()) - midnight(date)) / 86400000);
  return `${days === 0 ? 'Today' : days === 1 ? 'Yesterday' : dayMonth.format(date)}, ${clock.format(date)}`;
}
const size = (bytes) => (bytes < 1e9 ? `${Math.round(bytes / 1e6)} MB` : `${(bytes / 1e9).toFixed(1)} GB`);
const share = (at, all) => (all ? `${Math.min(99, Math.floor((100 * at) / all))}%` : '');

// ---- the Health history

let file = null; // in hand only until the page is left
let upload = ''; // tells this choice of a file from any other of the same size
let running = false;

function show(state, { at = 0, size: all = 0, readings = 0, until = '' } = {}) {
  const words = {
    restarted: ['Send it again', 'The server restarted before your history was read. Choose the same export.zip once more.', 'Not read yet'],
    none: [],
    sending: ['Sending', `${size(at)} of ${size(all)}. Stay on this page until it is sent.`, `Sending, ${share(at, all)}`],
    waiting: ['Waiting for the connection', `${at === null ? '' : `${size(at)} of ${size(all)} is there. `}It goes on by itself, so stay on this page.`, 'Waiting for the connection'],
    stopped: ['Sending stopped', 'It was tried a few times. What has arrived is kept, and it goes on from there.', 'Sending stopped'],
    queued: ['Waiting for another export', 'The server takes one at a time, and another is being sent or read. This one is tried again, so stay on this page.', 'Waiting for another export'],
    busy: ['Another export came first', 'The server takes one at a time, and another was still being sent or read. Try again when that one is in, or a minute after it stops.', 'Not sent'],
    toolarge: ['The file is too large', `Up to 4 GB can be sent, and this one has ${size(all)}. Without it, a sync reads only steps and the kinds you add or name to Claude.`, 'The file is too large'],
    resume: ['Sending stopped', `${size(at)} of ${size(all)} is there. Choose the same export.zip and it goes on from there.`, 'Sending stopped'],
    signin: ['You are signed out', 'Load the page again to sign in. Then choose the same export.zip and it goes on from there.', 'You are signed out'],
    reading: ['Reading your history', 'It is all sent. You can leave this page.', all ? `Reading, ${share(at, all)}` : 'Reading'],
    done: ['Your history is in', `${whole.format(readings)} readings, up to ${until && fullDay.format(new Date(`${until}T12:00`))}. You can delete export.zip from Files now, and never need to send another.`, until && `In, up to ${fullDay.format(new Date(`${until}T12:00`))}`],
    older: ['This export is an older one', 'You have sent a newer export already. Nothing was changed. You can delete this file, and never need to send another.', 'A newer export is in'],
    failed: ['The file could not be read', 'It may not be a Health export, or not a whole one. Export it again and choose the new file.', 'The file could not be read'],
  }[state];
  // The two waits and endings for another export look like the ones for a lost connection.
  $('history').dataset.state = { queued: 'waiting', busy: 'stopped', restarted: 'failed' }[state] || state;
  $('history-box').hidden = state === 'none';
  $('history-head').textContent = words[0] || '';
  $('history-say').textContent = words[1] || '';
  $('history-line').textContent = words[2] || 'Optional: all the years before today';
  const moving = at !== null && ['sending', 'waiting', 'resume', 'reading'].includes(state);
  $('history-share').textContent = moving ? share(at, all) : '';
  $('history-bar').hidden = !moving;
  $('history-bar').value = all ? at / all : 0;
  // A sync reads steps alone until the history or the person says which kinds are there.
  const without = ['none', 'failed', 'toolarge'].includes(state);
  for (const note of document.querySelectorAll('.no-history')) note.hidden = !without;
  $('steps-first').hidden = !without || !!lastSync;
  $('history-coming').hidden = without || ['done', 'older'].includes(state) || !!lastSync;
  $('reload').hidden = state !== 'signin';
  $('again').hidden = !['stopped', 'busy'].includes(state);
  $('pick').hidden = !['none', 'restarted', 'toolarge', 'resume', 'failed'].includes(state);
  $('pick-words').textContent = { resume: 'Choose export.zip to go on', failed: 'Choose another file', toolarge: 'Choose another file' }[state] || 'Choose export.zip';
}

// Signed out, Cloudflare Access answers with a way to its sign-in page and not with JSON.
class SignedOut extends Error {}
async function ask(address, options) {
  const answer = await fetch(address, { cache: 'no-store', redirect: 'manual', ...options });
  if (answer.type === 'opaqueredirect' || answer.status === 401 || answer.status === 403) throw new SignedOut();
  return answer;
}
async function askState() {
  const answer = await ask('/setup/state');
  if (!answer.ok) throw new Error('no state');
  return answer.json();
}

const pause = (ms) =>
  new Promise((go) => {
    const timer = setTimeout(go, ms);
    addEventListener('online', () => (clearTimeout(timer), go()), { once: true });
  });
const WAITS = [2000, 4000, 8000, 16000, 30000]; // one a try, and then it gives up

// The server is taking another export.
class Busy extends Error {}

// Sends the file from where the server is. Says how it ended: sent, signin, toolarge, busy or stopped.
async function pieces(file, upload) {
  let at = null; // until the server has said
  let known = false;
  let tries = 0;
  while (at < file.size) {
    try {
      if (!known) {
        const state = await askState();
        // The file may have arrived whole and only the answer about its last piece been lost.
        if (state.arrived === upload) return 'sent';
        at = state.state === 'sending' && state.size === file.size ? state.at : 0;
        known = true;
      }
      show('sending', { at, size: file.size });
      const answer = await ask(`/setup/export?at=${at}&size=${file.size}&upload=${upload}`, { method: 'PUT', body: file.slice(at, at + PIECE) });
      const held = (await answer.json()).at;
      if (answer.status === 413 && held === 0) return 'toolarge';
      // 409 names the place to go on from. Where that is this same place, the server is taking another export: wait.
      if (answer.status === 409 && held === at) throw new Busy();
      if (!(answer.ok || answer.status === 409) || !Number.isFinite(held) || held === at) throw new Error('not taken');
      at = held;
      tries = 0;
    } catch (failure) {
      if (failure instanceof SignedOut) return 'signin';
      const busy = failure instanceof Busy;
      if (tries === WAITS.length) return busy ? 'busy' : 'stopped';
      show(busy ? 'queued' : 'waiting', { at, size: file.size });
      await pause(WAITS[tries++]);
      known = false;
    }
  }
  return 'sent';
}

async function send() {
  running = true;
  let awake = null;
  // An iPhone that locks itself breaks the sending off.
  const stayAwake = async () => {
    try {
      if (!document.hidden) awake = await navigator.wakeLock.request('screen');
    } catch {}
  };
  await stayAwake();
  document.addEventListener('visibilitychange', stayAwake);
  const end = await pieces(file, upload);
  document.removeEventListener('visibilitychange', stayAwake);
  awake?.release();
  if (end !== 'sent') return show(end, { size: file.size }); // it stays so until the person taps
  file = null;
  running = false;
  tick('send');
  keep();
  look();
}
$('again').onclick = send;
$('file').onchange = () => {
  file = $('file').files[0];
  upload = Math.random().toString(36).slice(2); // randomUUID is missing over plain http, as cmd/dev serves a phone
  $('file').value = '';
  if (file) send();
};
$('reload').onclick = () => location.reload();

// ---- what the server knows

let timer;
async function look() {
  clearTimeout(timer);
  let state;
  try {
    state = await askState();
  } catch (failure) {
    if (!(failure instanceof SignedOut)) timer = setTimeout(look, 5000);
    return;
  }
  lastSync = state.last_sync ? new Date(state.last_sync) : null;
  $('last-sync').textContent = lastSync ? when(lastSync) : 'None yet';
  $('arrived').classList.toggle('in-now', !!lastSync && !stale());
  $('arrived').lastElementChild.textContent = lastSync
    ? `${stale() ? '' : 'It works. '}Last sync: ${when(lastSync)}`
    : 'Waiting for the first sync. It shows here when it is in.';
  sent = ['reading', 'done', 'older'].includes(state.state);
  $('step-1').classList.toggle('sent', sent);
  if (!running) show(state.restarted ? 'restarted' : state.state === 'sending' ? 'resume' : state.state, state);
  if (!running && sent && !place.ticks.includes('send')) {
    if (kept || !lastSync) (tick('send'), keep());
  }
  if (!running && state.state === 'failed') (tick('send', false), keep());
  draw();
  if (!document.hidden && (state.state === 'reading' || !lastSync)) timer = setTimeout(look, 3000);
}
document.addEventListener('visibilitychange', () => document.hidden || look());

// ---- the blue behind the clock, for as long as the blue is under it

const clear = () => ($('edge').hidden = $('top').getBoundingClientRect().bottom < 60);
addEventListener('scroll', clear, { passive: true });

// ---- to begin with

draw();
look().then(() => {
  // Found nothing kept, and yet it syncs: the set-up is over, so no step stands open.
  if (!kept && lastSync) open(null);
  else if (!kept && sent) open('step-2');
  else if (place.open && place.ticks.length + place.done.length) $(place.open).scrollIntoView();
});
