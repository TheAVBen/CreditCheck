'use strict';
/* netcheck web UI. No external dependencies: it must work on a truck LAN with no internet. */

const $ = (s) => document.querySelector(s);
const BROWSER = '__browser__';
const state = {
  status: null, settings: null, defaults: null, agents: [],
  test: null,          // test being shown (live or from history)
  live: false,         // true while a test is running (either mode)
  stageStart: null,    // ms timestamp the current stage started (for the bar)
  curStage: -1,
  browserAbort: null,
  openRows: new Set(),
};

/* ------------------------------------------------------------------ theme */
(function theme() {
  let t = 'dark';
  try { t = localStorage.getItem('nc-theme') || 'dark'; } catch (e) {}
  document.documentElement.dataset.theme = t;
  const b = document.createElement('button');
  b.className = 'ghost small'; b.textContent = t === 'dark' ? 'Light' : 'Dark'; b.title = 'Toggle theme';
  b.onclick = () => {
    const n = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = n; b.textContent = n === 'dark' ? 'Light' : 'Dark';
    try { localStorage.setItem('nc-theme', n); } catch (e) {}
    charts.forEach((c) => { c.draw(); });
  };
  document.addEventListener('DOMContentLoaded', () => $('.toolbar').prepend(b));
})();

/* ------------------------------------------------------------------ utils */
const fmt = (v, d = 2) => (v === null || v === undefined || Number.isNaN(v)) ? '–' : Number(v).toFixed(d);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const ratingPill = (r, big) => `<span class="rating ${r || 'none'}${big ? ' big' : ''}">${r ? r.toUpperCase() : '—'}</span>`;
const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();
async function api(path, opts = {}) {
  const r = await fetch(path, { headers: { 'Content-Type': 'application/json' }, ...opts });
  const txt = await r.text();
  let body = null;
  try { body = txt ? JSON.parse(txt) : null; } catch (e) { body = txt; }
  if (!r.ok) throw new Error((body && body.error) || txt || r.statusText);
  return body;
}
function pct(sorted, p) {
  if (!sorted.length) return 0;
  let i = Math.ceil(p / 100 * sorted.length) - 1;
  return sorted[Math.max(0, Math.min(sorted.length - 1, i))];
}

/* ----------------------------------------------------------------- charts */
class LineChart {
  constructor(canvas, legendEl, series) {
    this.c = canvas; this.legendEl = legendEl; this.series = series; // [{key,name,color,dash}]
    this.data = {}; this.refs = []; this.marks = []; this.xMax = 60; this.yMin = 1;
    this.legend();
    new ResizeObserver(() => this.draw()).observe(canvas);
  }
  legend() {
    this.legendEl.innerHTML = this.series.map((s) => `<span><i class="${s.dash === 'dot' ? 'dot' : s.dash ? 'dash' : ''}" style="border-color:var(${s.color})"></i>${esc(s.name)}</span>`).join('');
  }
  reset(xMax, marks) { this.data = {}; this.refs = []; this.xMax = xMax; this.marks = marks || []; this.draw(); }
  add(key, x, y) { if (y === null || y === undefined || Number.isNaN(y)) return; (this.data[key] ||= []).push([x, y]); this.schedule(); }
  ref(x0, x1, y, label) { this.refs.push({ x0, x1, y, label }); this.schedule(); }
  schedule() { if (!this.pending) { this.pending = true; requestAnimationFrame(() => { this.pending = false; this.draw(); }); } }
  draw() {
    const c = this.c, dpr = window.devicePixelRatio || 1;
    const w = c.clientWidth, h = c.clientHeight;
    if (!w || !h) return;
    c.width = w * dpr; c.height = h * dpr;
    const g = c.getContext('2d'); g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, w, h);
    const L = 44, R = 8, T = 18, B = 20, pw = w - L - R, ph = h - T - B;
    let ymax = this.yMin;
    for (const s of this.series) for (const [, y] of (this.data[s.key] || [])) ymax = Math.max(ymax, y);
    for (const r of this.refs) ymax = Math.max(ymax, r.y);
    ymax = niceCeil(ymax * 1.08);
    const X = (x) => L + Math.min(1, x / this.xMax) * pw, Y = (y) => T + ph - (y / ymax) * ph;
    const font = (sz, wt = 400) => `${wt} ${sz}px ${css('--mono')}`;
    const grid = Object.values(this.data).some(points => points.length >= 5);
    // grid
    g.strokeStyle = css('--line'); g.globalAlpha = .6; g.lineWidth = 1; g.fillStyle = css('--muted'); g.font = font(10);
    g.textAlign = 'right'; g.textBaseline = 'middle';
    for (let i = 0; i <= 4; i++) {
      const v = ymax * i / 4, y = Math.round(Y(v)) + .5;
      if (grid) { g.beginPath(); g.moveTo(L, y); g.lineTo(w - R, y); g.stroke(); }
      g.globalAlpha = 1; g.fillText(trimNum(v), L - 6, y); g.globalAlpha = .6;
    }
    // stage marks
    g.textAlign = 'left'; g.textBaseline = 'top'; g.font = `700 9px ${css('--font') || 'sans-serif'}`;
    for (const m of this.marks) {
      const x = Math.round(X(m.x)) + .5;
      g.globalAlpha = 1; g.fillStyle = css('--muted'); g.fillText(m.label.toUpperCase(), x + 4, 2);
    }
    g.globalAlpha = 1;
    // reference (target) lines
    g.strokeStyle = css('--s-ref'); g.setLineDash([5, 4]); g.lineWidth = 1;
    for (const r of this.refs) { g.beginPath(); g.moveTo(X(r.x0), Y(r.y)); g.lineTo(X(r.x1), Y(r.y)); g.stroke(); }
    g.setLineDash([]);
    // series
    for (const s of this.series) {
      const pts = this.data[s.key]; if (!pts || !pts.length) continue;
      g.strokeStyle = css(s.color); g.lineWidth = 2; g.setLineDash(s.dash === 'dot' ? [2, 3] : s.dash ? [6, 4] : []); g.lineJoin = 'round';
      g.beginPath();
      let prev = null;
      for (const [x, y] of pts) {
        if (prev === null || x - prev > 2.5) g.moveTo(X(x), Y(y)); else g.lineTo(X(x), Y(y));
        prev = x;
      }
      g.stroke();
      if (pts.length === 1) { g.fillStyle = css(s.color); g.beginPath(); g.arc(X(pts[0][0]), Y(pts[0][1]), 2.5, 0, 7); g.fill(); }
    }
    g.setLineDash([]);
  }
}
function niceCeil(v) {
  if (v <= 0) return 1;
  const e = Math.pow(10, Math.floor(Math.log10(v))), m = v / e;
  return (m <= 1 ? 1 : m <= 2 ? 2 : m <= 2.5 ? 2.5 : m <= 5 ? 5 : 10) * e;
}
function trimNum(v) { return v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1).replace(/\.0$/, '') : v >= 1 ? v.toFixed(2).replace(/\.?0+$/, '') : v.toFixed(3).replace(/\.?0+$/, '') || '0'; }

const charts = [];
let cTp, cRtt, cJit, cLoss;
function initCharts() {
  cTp = new LineChart($('#c-tp'), $('#lg-tp'), [
    { key: 'down', name: 'Down', color: '--s-down' }, { key: 'up', name: 'Up', color: '--s-up', dash: true }]);
  cRtt = new LineChart($('#c-rtt'), $('#lg-rtt'), [
    { key: 'avg', name: 'Avg', color: '--s-down' }, { key: 'max', name: 'Max', color: '--s-ref', dash: true }]);
  cJit = new LineChart($('#c-jit'), $('#lg-jit'), [
    { key: 'down', name: 'Down', color: '--s-down' }, { key: 'up', name: 'Up', color: '--s-up', dash: true },
    { key: 'dd', name: 'Dante down', color: '--s-dante', dash: 'dot' }]);
  cLoss = new LineChart($('#c-loss'), $('#lg-loss'), [
    { key: 'down', name: 'Down', color: '--s-down' }, { key: 'up', name: 'Up', color: '--s-up', dash: true }]);
  cJit.yMin = 0.05; cRtt.yMin = 0.2; cLoss.yMin = 0.1;
  charts.push(cTp, cRtt, cJit, cLoss);
}
function stageOffsets(stages) {
  const off = []; let t = 0;
  for (const s of stages) { off.push(t); t += s.duration_s + 1; }
  return { off, total: Math.max(t, 1) };
}
function resetCharts(test) {
  const { off, total } = stageOffsets(test.stages);
  const marks = test.stages.map((s, i) => ({ x: off[i], label: s.kind === 'idle' ? 'Idle' : s.name.replace(' Mbit/s', 'M') }));
  charts.forEach((c) => c.reset(total, marks));
  test.stages.forEach((s, i) => { if (s.kind === 'load') cTp.ref(off[i], off[i] + s.duration_s, s.target_mbps); });
  const browser = test.mode === 'browser';
  cLoss.c.closest('.chart').hidden = browser;
  cJit.legendEl.lastElementChild.hidden = browser || !test.settings?.dante;
  $('#charts').hidden = false;
}
function plotEvent(test, ev) {
  if (!test) return;
  const { off } = stageOffsets(test.stages);
  const x = (off[ev.stage] ?? 0) + (ev.t || 0);
  if (ev.up) { cTp.add('up', x, ev.up.mbps); cJit.add('up', x, ev.up.jitter_ms); cLoss.add('up', x, ev.up.loss_pct); }
  if (ev.down) { cTp.add('down', x, ev.down.mbps); cJit.add('down', x, ev.down.jitter_ms); cLoss.add('down', x, ev.down.loss_pct); }
  if (ev.dante_down) cJit.add('dd', x, ev.dante_down.jitter_ms);
  if (ev.rtt && ev.rtt.count) { cRtt.add('avg', x, ev.rtt.avg_ms); cRtt.add('max', x, ev.rtt.max_ms); }
}

/* --------------------------------------------------------- render: status */
function renderPlan(s) {
  const direction = { both: 'Both ways', up: 'Upload', down: 'Download' }[s.direction];
  const audio = s.dante && $('#target').value !== BROWSER;
  const stages = s.rates_mbps.map(rate => [direction, `${rate} Mbit/s`, s.stage_duration_s]);
  if (s.idle_duration_s) stages.unshift(['Baseline', 'Idle', s.idle_duration_s]);
  const seconds = s.idle_duration_s + s.rates_mbps.length * s.stage_duration_s;
  $('#duration').textContent = `${seconds} s total sampling`;
  $('#plan').innerHTML = stages.map(([label, value, duration]) =>
    `<div class="chip"><div class="s">${esc(label)}</div><div class="n mono">${esc(value)}</div><span class="mono">${esc(duration)} s</span></div>`
  ).join('') + (audio ? '<div class="chip"><div class="s">Dante-style</div><div class="n mono">1 ms</div>Loaded stages</div>' : '');
}
function renderTargets() {
  const sel = $('#target'), cur = sel.value;
  const opts = state.agents.map((a) => `<option value="${esc(a.name)}">${esc(a.self ? 'This server (loopback self-test)' : `Agent: ${a.name} (${a.addr})`)}</option>`);
  opts.push(`<option value="${BROWSER}">This device's browser (WebSocket/TCP)</option>`);
  sel.innerHTML = opts.join('');
  const names = [...state.agents.map((a) => a.name), BROWSER];
  const remote = state.agents.find((a) => !a.self);
  sel.value = names.includes(cur) ? cur : (remote ? remote.name : (state.agents.length ? BROWSER : BROWSER));
  renderTargetHelp();
}
function renderTargetHelp() {
  const v = $('#target').value, a = state.agents.find((x) => x.name === v);
  let h;
  if (v === BROWSER) h = 'WebSocket test from this device. Select a UDP agent for packet loss and Dante timing.';
  else if (a && a.self) h = 'Server self-test only. Select a remote agent to measure the LAN.';
  else if (a) h = `UDP test between this server and agent "${a.name}" at ${a.addr}${a.kernel_ts ? ', kernel receive timestamps' : ''}.`;
  else h = '';
  $('#targetHelp').textContent = h;
  if (state.settings) renderPlan(state.settings);
}

/* -------------------------------------------------------- render: progress */
function renderProgress(test) {
  $('#progressCard').hidden = false;
  const running = test.status === 'running';
  $('#progressTitle').textContent = running ? `Running against ${test.agent}` : `Finished: ${test.status}`;
  $('#overall').innerHTML = running ? '' : ratingPill(test.rating, true);
  $('#stageChips').innerHTML = test.stages.map((s, i) => {
    let cls = s.rating || '', st = s.rating ? s.rating : (s.rtt ? 'Measured' : 'Pending');
    if (running && i === state.curStage && !s.rating) { cls = 'active'; st = 'Running'; }
    if (s.error) st = 'Error';
    return `<div class="chip ${cls}"><div class="n">${esc(s.name)}</div><div class="s">${esc(st)}</div></div>`;
  }).join('');
  $('#bar').parentElement.hidden = !running;
  if (!running) $('#bar').style.width = '100%';
}
setInterval(() => {
  if (!state.live || !state.test || state.stageStart === null) return;
  const t = state.test, { off, total } = stageOffsets(t.stages);
  const s = t.stages[state.curStage]; if (!s) return;
  const el = Math.min(s.duration_s, (Date.now() - state.stageStart) / 1000);
  $('#bar').style.width = `${Math.min(100, (off[state.curStage] + el) / total * 100)}%`;
}, 250);

/* --------------------------------------------------------- render: results */
function labelCells(table) {
  const headings = Array.from(table.tHead.rows[0].cells, cell => cell.textContent);
  for (const row of table.tBodies[0].rows) {
    if (row.cells.length !== headings.length) continue;
    Array.from(row.cells).forEach((cell, index) => { cell.dataset.label = headings[index]; });
  }
}
function pair(a, b, d, key) {
  const v = (s) => (s ? fmt(s[key], d) : '–');
  return `${v(a)} / ${v(b)}`;
}
function renderResults(test) {
  $('#resultsCard').hidden = false;
  const when = new Date(test.started_at).toLocaleString();
  $('#resultsTitle').innerHTML = `${esc(test.agent)}${test.label ? ' · ' + esc(test.label) : ''} <span class="label mono">${esc(when)}</span> ${test.status !== 'running' ? ratingPill(test.rating) : ''}`;
  const hasDante = test.stages.some((s) => s.dante_up || s.dante_down);
  const head = `<thead><tr><th>Stage</th><th>Down Mbit/s</th><th>Up Mbit/s</th><th>Loss d / u %</th><th>RTT p50 / p95 ms</th><th>+Latency ms</th><th>Jitter d / u ms</th><th>PDV p99 d / u ms</th>${hasDante ? '<th>Dante late %</th><th>Dante min latency</th>' : ''}<th>Rating</th></tr></thead>`;
  const rows = test.stages.map((s, i) => {
    const sub = (x) => (x ? `<span class="sub">sent ${fmt(x.sent_mbps, 2)}</span>` : '');
    const rtt = s.rtt && s.rtt.received ? `${fmt(s.rtt.p50_ms, 3)} / ${fmt(s.rtt.p95_ms, 3)}` : '–';
    let dante = '';
    if (hasDante) {
      const ds = [s.dante_down, s.dante_up].filter(Boolean);
      const late = ds.length ? Math.max(...ds.map((d) => d.late_pct ?? 0)) : null;
      const sugg = ds.map((d) => d.suggested_latency_ms).filter((v) => v !== undefined && v !== null);
      const sv = sugg.length ? (sugg.some((v) => v < 0) ? '>10 ms' : `${Math.max(...sugg)} ms`) : '–';
      dante = `<td>${late === null ? '–' : fmt(late, 4)}</td><td>${sv}</td>`;
    }
    const target = s.kind === 'idle' ? '' : `<span class="sub">target ${fmt(s.target_mbps, 0)}</span>`;
    const main = `<tr class="stage" data-i="${i}"><td class="txt"><b>${esc(s.name)}</b>${target}${s.error ? `<span class="sub bad">${esc(s.error)}</span>` : ''}</td>
      <td>${s.down ? fmt(s.down.rx_mbps, 2) : '–'}${sub(s.down)}</td><td>${s.up ? fmt(s.up.rx_mbps, 2) : '–'}${sub(s.up)}</td>
      <td>${test.mode === 'browser' ? 'N/A' : pair(s.down, s.up, 3, 'loss_pct')}</td><td>${rtt}</td><td>${s.added_latency_ms !== undefined && s.added_latency_ms !== null ? fmt(s.added_latency_ms, 3) : '–'}</td>
      <td>${pair(s.down, s.up, 3, 'jitter_ms')}</td><td>${pair(s.down, s.up, 3, 'pdv_p99_ms')}</td>${dante}<td>${ratingPill(s.rating)}</td></tr>`;
    if (!state.openRows.has(i)) return main;
    const ms = (s.metrics || []).map((m) => `<div class="metric"><span>${esc(m.label)}<span class="sub v">${fmt(m.value, m.unit === 'ms' ? 3 : 2)} ${esc(m.unit)}</span></span>${ratingPill(m.rating)}</div>`).join('');
    const extra = [];
    if (s.rtt && s.rtt.received) extra.push(`RTT min ${fmt(s.rtt.min_ms, 3)} · max ${fmt(s.rtt.max_ms, 3)} · RTT jitter ${fmt(s.rtt.jitter_ms, 3)} ms · probe loss ${fmt(s.rtt.loss_pct, 2)}%`);
    for (const [n, x] of [['Down', s.down], ['Up', s.up], ['Dante down', s.dante_down], ['Dante up', s.dante_up]]) {
      if (!x) continue;
      extra.push(`${n}: ${x.rx_packets} of ${x.sent_packets} packets, ${x.reordered} reordered, ${x.duplicates} dup, jitter peak ${fmt(x.jitter_peak_ms, 3)} ms, PDV max ${fmt(x.pdv_max_ms, 3)} ms${x.late_pct !== undefined ? `, late ${fmt(x.late_pct, 4)}%` : ''}`);
    }
    return main + `<tr class="detail"><td colspan="${hasDante ? 11 : 9}"><div class="metric-list">${ms || '<span class="empty">No rated metrics.</span>'}</div><div class="notes">${extra.map((e) => `<p class="mono">${esc(e)}</p>`).join('')}</div></td></tr>`;
  }).join('');
  $('#resultsTable').innerHTML = head + `<tbody>${rows || '<tr><td class="empty" colspan="9">Waiting for the first stage.</td></tr>'}</tbody>`;
  labelCells($('#resultsTable'));
  $('#resultsTable').querySelectorAll('tr.stage').forEach((tr) => {
    tr.tabIndex = 0;
    tr.setAttribute('aria-expanded', state.openRows.has(+tr.dataset.i));
    tr.onkeydown = e => {
      if (e.key !== 'Enter' && e.key !== ' ') return;
      e.preventDefault();
      tr.click();
      $(`#resultsTable [data-i="${tr.dataset.i}"]`).focus();
    };
    tr.onclick = () => {
      const i = +tr.dataset.i;
      if (state.openRows.has(i)) state.openRows.delete(i);
      else state.openRows.add(i);
      renderResults(state.test);
    };
  });
  const acts = test.id && test.status !== 'running'
    ? `<a class="btn small" href="api/results/${esc(test.id)}?download=1">JSON</a><a class="btn small" href="api/results/${esc(test.id)}/csv">CSV</a>` : '';
  $('#resultActions').innerHTML = acts;
  const notes = [];
  if (test.mode === 'browser') notes.push('Browser mode: TCP via WebSocket. Packet loss is unavailable because TCP retransmits, so problems show as latency, jitter and lower throughput instead. Browser timers add up to a few ms of their own jitter.');
  if (test.mode === 'agent' && !test.kernel_timestamps) notes.push('Receive times came from user space, not the kernel, so jitter includes some scheduler noise.');
  if (test.agent === 'self-loopback') notes.push('Loopback self-test: traffic never left the server host.');
  $('#notes').innerHTML = notes.map((n) => `<p>${esc(n)}</p>`).join('');
}

/* --------------------------------------------------------- render: history */
async function loadHistory() {
  let list = [];
  try { list = await api('api/results'); } catch (e) { $('#historyTable').innerHTML = `<tr><td class="empty">${esc(e.message)}</td></tr>`; return; }
  if (!list.length) { $('#historyTable').innerHTML = '<tr><td class="empty">No saved tests yet.</td></tr>'; return; }
  $('#historyTable').innerHTML = `<thead><tr><th>When</th><th>Far end</th><th>Label</th><th>Stages</th><th>Rating</th><th></th></tr></thead><tbody>` +
    list.map((t) => `<tr><td>${esc(new Date(t.started_at).toLocaleString())}</td><td class="txt">${esc(t.agent)}${t.mode === 'browser' ? ' <span class="label">browser</span>' : ''}</td>
      <td class="txt">${esc(t.label || '')}</td><td>${t.stages.length}</td><td>${ratingPill(t.rating)}</td>
      <td><div class="actions"><button class="small" data-view="${esc(t.id)}">View</button><a class="btn small" href="api/results/${esc(t.id)}?download=1">JSON</a><a class="btn small" href="api/results/${esc(t.id)}/csv">CSV</a><button class="small ghost" data-del="${esc(t.id)}">Delete</button></div></td></tr>`).join('') + '</tbody>';
  labelCells($('#historyTable'));
  $('#historyTable').querySelectorAll('[data-view]').forEach((b) => b.onclick = async () => {
    if (state.live) return;
    const t = await api(`api/results/${b.dataset.view}`);
    showStored(t);
    $('#resultsCard').scrollIntoView({ behavior: 'smooth' });
  });
  $('#historyTable').querySelectorAll('[data-del]').forEach((b) => b.onclick = async () => {
    if (!confirm('Delete this saved test?')) return;
    await api(`api/results/${b.dataset.del}`, { method: 'DELETE' }); loadHistory();
  });
}
function showStored(t) {
  state.test = t; state.openRows.clear();
  resetCharts(t);
  for (const ev of t.series || []) plotEvent(t, ev);
  renderProgress(t); renderResults(t);
}

/* ------------------------------------------------------------ agent mode */
function connectEvents() {
  const es = new EventSource('api/events');
  es.onopen = () => { $('#connLight').className = 'light ok'; $('#connText').textContent = 'Connected'; };
  es.onerror = () => { $('#connLight').className = 'light fault'; $('#connText').textContent = 'Reconnecting'; };
  es.onmessage = (m) => {
    const ev = JSON.parse(m.data);
    if (ev.type === 'agents') { state.agents = ev.agents || []; renderTargets(); }
    else if (ev.type === 'test') onTestEvent(ev.test);
    else if (ev.type === 'stage') { state.curStage = ev.index; state.stageStart = Date.now(); if (state.test) renderProgress(state.test); }
    else if (ev.type === 'iv' && state.test && state.test.status === 'running' && state.test.mode === 'agent') plotEvent(state.test, ev);
  };
}
function onTestEvent(t) {
  if (state.browserAbort) return; // this tab is busy with its own browser test
  const isNew = !state.test || state.test.id !== t.id;
  state.test = t;
  if (isNew) { state.openRows.clear(); resetCharts(t); if (t.status === 'running') { state.curStage = t.stages.findIndex((s) => !s.rating); state.stageStart = Date.now(); } }
  state.live = t.status === 'running';
  setRunning(state.live);
  renderProgress(t); renderResults(t);
  if (!state.live) { state.stageStart = null; loadHistory(); }
}
function setRunning(on) {
  $('#startBtn').hidden = on; $('#stopBtn').hidden = !on; $('#settingsBtn').disabled = on; $('#target').disabled = on;
}
async function startTest() {
  const target = $('#target').value;
  if (target === BROWSER) return runBrowserTest();
  try {
    await api('api/tests', { method: 'POST', body: JSON.stringify({ agent: target, label: $('#label').value }) });
  } catch (e) { alert(`Could not start: ${e.message}`); }
}

/* ---------------------------------------------------------- browser mode */
function openWS(path) {
  const u = new URL(path, location.href); u.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
  const ws = new WebSocket(u); ws.binaryType = 'arraybuffer';
  return new Promise((res, rej) => { ws.onopen = () => res(ws); ws.onerror = () => rej(new Error(`WebSocket ${path} failed (is an agent test running?)`)); });
}
function rttStats(samples, sent) {
  const r = { sent, received: samples.length, loss_pct: sent ? (sent - samples.length) / sent * 100 : 0 };
  if (!samples.length) return r;
  const s = [...samples].sort((a, b) => a - b);
  let j = 0; for (let i = 1; i < samples.length; i++) j += Math.abs(samples[i] - samples[i - 1]);
  Object.assign(r, { min_ms: s[0], max_ms: s[s.length - 1], avg_ms: samples.reduce((a, b) => a + b, 0) / samples.length,
    p50_ms: pct(s, 50), p95_ms: pct(s, 95), p99_ms: pct(s, 99), jitter_ms: samples.length > 1 ? j / (samples.length - 1) : 0 });
  return r;
}
class BrowserRx { // mirror of the Go StreamRx for the download direction
  constructor() { this.n = 0; this.bytes = 0; this.j = 0; this.jSum = 0; this.jN = 0; this.jPeak = 0; this.prev = null; this.tr = []; this.min = Infinity; this.maxSeq = -1; this.re = 0; this.iv = { b: 0, n: 0, t: performance.now() }; }
  add(seq, sendMs, recvMs, len) {
    this.n++; this.bytes += len; this.iv.b += len; this.iv.n++;
    if (seq < this.maxSeq) this.re++; else this.maxSeq = seq;
    const tr = recvMs - sendMs;
    if (this.prev !== null) { const d = Math.abs(tr - this.prev); this.j += (d - this.j) / 16; this.jSum += this.j; this.jN++; this.jPeak = Math.max(this.jPeak, this.j); }
    this.prev = tr; this.tr.push(tr); this.min = Math.min(this.min, tr);
  }
  snap(t) { const now = performance.now(), dt = (now - this.iv.t) / 1000; const r = { t, mbps: dt > 0 ? this.iv.b * 8 / dt / 1e6 : 0, jitter_ms: this.j, loss_pct: 0 }; this.iv = { b: 0, n: 0, t: now }; return r; }
  result(sent, sentMbps, dur, size) {
    const pdv = this.tr.map((t) => t - this.min).sort((a, b) => a - b);
    const lost = Math.max(0, sent - this.n);
    return { sent_packets: sent, sent_mbps: sentMbps, rx_packets: this.n, rx_mbps: this.bytes * 8 / dur / 1e6, lost, loss_pct: sent ? lost / sent * 100 : 0,
      reordered: this.re, duplicates: 0, jitter_ms: this.jN ? this.jSum / this.jN : 0, jitter_peak_ms: this.jPeak, jitter_final_ms: this.j,
      pdv_p50_ms: pct(pdv, 50), pdv_p99_ms: pct(pdv, 99), pdv_p999_ms: pct(pdv, 99.9), pdv_max_ms: pdv.length ? pdv[pdv.length - 1] : 0, packet_size: size };
  }
}
async function browserStage(stage, set, test, idx, abort) {
  const dur = stage.duration_s, bps = stage.target_mbps * 1e6;
  const doDown = set.direction !== 'up', doUp = set.direction !== 'down';
  const t0 = performance.now();
  const probeMs = Math.max(20, set.probe_interval_ms);
  const rtts = [], ivR = []; let pSent = 0;
  const probe = await openWS('ws/browser/probe');
  probe.onmessage = (m) => { const [, sent] = String(m.data).split(','); const r = performance.now() - parseFloat(sent); rtts.push(r); ivR.push(r); };
  const pTimer = setInterval(() => { if (probe.readyState === 1) { probe.send(`p,${performance.now()}`); pSent++; } }, probeMs);

  let downDone = Promise.resolve(null), upDone = Promise.resolve(null), rx = null, upIv = null, upTimer = null, upWs = null, downWs = null;
  if (doDown) {
    rx = new BrowserRx();
    downWs = await openWS(`ws/browser/down?mbps=${stage.target_mbps}&dur=${dur}`);
    downDone = new Promise((res) => {
      let fin = null;
      downWs.onmessage = (m) => {
        if (typeof m.data === 'string') { fin = JSON.parse(m.data); return; }
        const dv = new DataView(m.data); rx.add(dv.getUint32(0), dv.getFloat64(4), performance.now(), m.data.byteLength);
      };
      downWs.onclose = () => res(fin);
    });
  }
  if (doUp) {
    upWs = await openWS(`ws/browser/up?dur=${dur}`);
    const size = Math.round(Math.max(256, Math.min(65536, bps / 8 / 500)));
    const buf = new ArrayBuffer(size), dv = new DataView(buf);
    let seq = 0, sentBytes = 0; const st = performance.now();
    upDone = new Promise((res) => {
      upWs.onmessage = (m) => { const msg = JSON.parse(m.data); if (msg.type === 'iv') upIv = msg.up; else if (msg.type === 'result') res(msg.up); };
      upWs.onclose = () => res(null);
    });
    upTimer = setInterval(() => {
      const now = performance.now(), el = (now - st) / 1000;
      if (el >= dur) {
        clearInterval(upTimer); upTimer = null;
        upWs.send(JSON.stringify({ type: 'done', sent: seq, sent_mbps: sentBytes * 8 / dur / 1e6, elapsed_s: dur }));
        return;
      }
      let budget = bps * el / 8 - sentBytes;
      budget = Math.min(budget, bps * 0.01 / 8 + size); // never burst more than ~10 ms of catch-up
      while (budget >= size && upWs.bufferedAmount < 4 * 1024 * 1024) {
        dv.setUint32(0, seq); dv.setFloat64(4, performance.now()); upWs.send(buf);
        seq++; sentBytes += size; budget -= size;
      }
      if (upWs.bufferedAmount >= 4 * 1024 * 1024) sentBytes = Math.max(sentBytes, bps * el / 8 - size); // can't keep up: drop the backlog
    }, 4);
  }
  const ivTimer = setInterval(() => {
    const t = (performance.now() - t0) / 1000;
    const ev = { stage: idx, t };
    if (rx) ev.down = rx.snap(t);
    if (upIv) { ev.up = upIv; upIv = null; }
    if (ivR.length) { ev.rtt = { count: ivR.length, avg_ms: ivR.reduce((a, b) => a + b, 0) / ivR.length, max_ms: Math.max(...ivR) }; ivR.length = 0; }
    test.series.push(ev); plotEvent(test, ev);
  }, 1000);
  const abortP = new Promise((res) => { abort.onabort = res; });
  const [dFin, upRes] = await Promise.race([Promise.all([downDone, upDone]), abortP.then(() => [null, null])]);
  clearInterval(ivTimer); clearInterval(pTimer); if (upTimer) clearInterval(upTimer);
  await new Promise((r) => setTimeout(r, 300));
  [probe, downWs, upWs].forEach((w) => w && w.close());
  const res = { ...stage, rtt: rttStats(rtts, pSent) };
  if (rx && dFin) res.down = rx.result(dFin.sent, dFin.sent_mbps, dur, dFin.msg_size);
  if (upRes) res.up = upRes;
  if ((doDown && !res.down) || (doUp && !res.up)) res.error = 'Incomplete WebSocket transfer'; if (abort.aborted) res.error = 'aborted';
  return res;
}
async function runBrowserTest() {
  const set = JSON.parse(JSON.stringify(state.settings)); set.dante = false;
  const stages = [];
  if (set.idle_duration_s > 0) stages.push({ name: 'Idle baseline', kind: 'idle', target_mbps: set.idle_rate_mbps, duration_s: set.idle_duration_s });
  for (const r of set.rates_mbps) stages.push({ name: `${r} Mbit/s`, kind: 'load', target_mbps: r, duration_s: set.stage_duration_s });
  stages.forEach((s, i) => s.index = i);
  const test = { mode: 'browser', agent: 'browser', label: $('#label').value, status: 'running', started_at: new Date().toISOString(), settings: set, stages: stages.map((s) => ({ ...s })), series: [] };
  const abort = { aborted: false, onabort: null, abort() { this.aborted = true; this.onabort && this.onabort(); } };
  state.browserAbort = abort; state.test = test; state.live = true; state.openRows.clear();
  setRunning(true); resetCharts(test); renderResults(test);
  try {
    for (let i = 0; i < stages.length && !abort.aborted; i++) {
      state.curStage = i; state.stageStart = Date.now(); renderProgress(test);
      test.stages[i] = await browserStage(stages[i], set, test, i, abort);
      renderProgress(test); renderResults(test);
    }
    test.status = abort.aborted ? 'aborted' : 'done';
    if (abort.aborted) test.stages = test.stages.filter((s) => s.rtt);
    const saved = await api('api/results', { method: 'POST', body: JSON.stringify(test) });
    saved.series = test.series;
    state.test = saved;
  } catch (e) {
    alert(`Browser test failed: ${e.message}`);
    test.status = 'error';
  } finally {
    state.browserAbort = null; state.live = false; state.stageStart = null;
    setRunning(false); renderProgress(state.test); renderResults(state.test); loadHistory();
  }
}

/* ---------------------------------------------------------------- settings */
function fillSettings(s) {
  const f = $('#settingsForm');
  f.rates.value = s.rates_mbps.join(', ');
  for (const k of ['stage_duration_s', 'idle_duration_s', 'direction', 'packet_size', 'probe_interval_ms', 'dante_budget_ms', 'dante_packet_size']) f[k].value = s[k];
  f.dante.checked = s.dante;
  const metrics = state.status.metrics;
  $('#thTable').innerHTML = '<thead><tr><th>Metric</th><th>Pass</th><th>Warn</th></tr></thead><tbody>' + metrics.map((m) => {
    const t = s.thresholds[m.key] || { pass: 0, warn: 0 };
    return `<tr><td>${esc(m.label)} <span class="label">${esc(m.unit)} ${m.higher_better ? '≥' : '≤'}</span></td><td><input type="number" step="any" data-k="${m.key}" data-f="pass" value="${t.pass}"></td><td><input type="number" step="any" data-k="${m.key}" data-f="warn" value="${t.warn}"></td></tr>`;
  }).join('') + '</tbody>';
}
function readSettings() {
  const f = $('#settingsForm'), s = JSON.parse(JSON.stringify(state.settings));
  s.rates_mbps = f.rates.value.split(/[,\s]+/).filter(Boolean).map(Number);
  for (const k of ['stage_duration_s', 'idle_duration_s', 'packet_size', 'probe_interval_ms', 'dante_packet_size']) s[k] = parseInt(f[k].value, 10);
  s.dante_budget_ms = parseFloat(f.dante_budget_ms.value);
  s.direction = f.direction.value; s.dante = f.dante.checked;
  f.querySelectorAll('[data-k]').forEach((i) => { (s.thresholds[i.dataset.k] ||= {})[i.dataset.f] = parseFloat(i.value); });
  return s;
}

/* -------------------------------------------------------------------- boot */
async function boot() {
  initCharts();
  state.status = await api('api/status');
  state.settings = state.status.settings; state.agents = state.status.agents || [];
  renderTargets();
  $('#target').onchange = renderTargetHelp;
  $('#startBtn').onclick = startTest;
  $('#stopBtn').onclick = async () => { if (state.browserAbort) state.browserAbort.abort(); else await api('api/tests/current/abort', { method: 'POST' }); };
  const dlg = $('#settingsDlg');
  $('#settingsBtn').onclick = () => { $('#settingsErr').textContent = ''; fillSettings(state.settings); dlg.showModal(); };
  $('#cancelBtn').onclick = () => dlg.close();
  $('#resetBtn').onclick = async () => fillSettings(await api('api/settings/defaults'));
  $('#settingsForm').onsubmit = async (e) => {
    e.preventDefault();
    try { state.settings = await api('api/settings', { method: 'PUT', body: JSON.stringify(readSettings()) }); dlg.close(); renderTargetHelp(); }
    catch (err) { $('#settingsErr').textContent = err.message; }
  };
  connectEvents();
  loadHistory();
}
boot().catch((e) => { document.body.insertAdjacentHTML('beforeend', `<p class="err" style="padding:16px">Failed to load: ${esc(e.message)}</p>`); });
