'use strict';
const $ = s => document.querySelector(s);
const $$ = s => [...document.querySelectorAll(s)];
let S = null;
const picked = new Set();

function el(tag, props, ...kids) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...kids.filter(k => k != null));
  return e;
}
function say(text, err) {
  const m = $('#msg');
  m.textContent = text; m.className = err ? 'err' : ''; m.hidden = !text;
}
async function call(path, data) {
  const r = await fetch('/api/' + path, data === undefined ? {} :
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) });
  const v = await r.json().catch(() => ({ error: 'The connector gave no answer' }));
  if (!r.ok) throw new Error(v.error);
  return v;
}
// Runs an action with its button disabled and shows any error.
async function busy(btn, f) {
  btn.disabled = true; say('Working…');
  try { const m = await f(); say(m || ''); }
  catch (e) { say(e.message, true); }
  btn.disabled = false;
  await load().catch(e => say(e.message, true));
}

async function load() { S = await call('state'); draw(); }

const done = p => p.result && (p.result.state === 'posted' || p.result.state === 'exists');
const missing = p => p.result && p.result.state === 'missing';
const ready = p => !p.problems.length && !done(p) && !missing(p);

function draw() {
  $('#where').textContent = S.config.company ? `${S.config.company} · port ${S.config.tallyPort}` : 'No Tally company chosen';
  $('#ledgers').replaceChildren(...S.ledgers.map(l => el('option', { value: l })));
  const open = new Set(S.plans.filter(ready).map(p => p.invoice.no));
  for (const no of picked) if (!open.has(no)) picked.delete(no);
  $('#rows').replaceChildren(...S.plans.map(row));
  $('#empty').hidden = S.plans.length > 0;
  $('#machine').textContent = S.machine;
  $('#lic').textContent = S.licenseError ? 'Not active: ' + S.licenseError :
    `Active for ${S.license.customer} (PAN ${S.license.pan}) until ${S.license.expires}`;
  $('#lic').className = S.licenseError ? 'bad' : 'ok';
  count();
}
function count() {
  $('#post').disabled = !picked.size;
  $('#post').textContent = picked.size ? `Post ${picked.size} to Tally` : 'Post to Tally';
  const open = S.plans.filter(ready).length;
  $('#all').checked = open > 0 && picked.size === open;
  $('#all').disabled = !open;
}

function row(p) {
  const i = p.invoice;
  const box = el('input', { type: 'checkbox', checked: picked.has(i.no), disabled: !ready(p) });
  box.setAttribute('aria-label', 'Select ' + i.no);
  box.onchange = () => { box.checked ? picked.add(i.no) : picked.delete(i.no); count(); };

  const party = el('td', {}, i.buyer.name, el('div', { className: 'sub' }, i.buyer.gstin),
    p.party ? el('div', { className: 'sub' }, '→ ' + p.party) : null);
  if (!done(p) && S.ledgers.length && (p.noParty || p.options.length > 1)) party.append(chooser(p));

  const gst = Number(i.igst) ? `IGST ${i.igst}` : `CGST ${i.cgst}\nSGST ${i.sgst}`;
  const st = el('td', {});
  if (p.result) st.append(el('div', { className: done(p) ? 'ok' : 'bad' }, p.result.message));
  if (missing(p) && !p.problems.length) {
    const b = el('button', { className: 'ghost' }, 'Post again');
    b.onclick = () => confirm(`Post ${i.no} again? Do this only if it was deleted in Tally.`) &&
      busy(b, async () => { await call('post', { invoices: [i.no], again: true }); return i.no + ' posted again'; });
    st.append(b);
  }
  if (!done(p)) for (const x of p.problems) if (!p.result || p.result.message !== x) st.append(el('div', { className: 'bad' }, x));
  if (ready(p) && !p.result) st.append(el('div', { className: 'ok' }, 'Ready'));

  return el('tr', {}, el('td', {}, box), el('td', { className: 'nowrap' }, p.dateText),
    el('td', {}, el('div', { className: 'nowrap' }, i.no), el('div', { className: 'sub' }, [i.jobNo, i.hblNo, i.source].filter(Boolean).join(' · '))), party,
    el('td', {}, ...p.lines.map(l => el('div', {}, `${l.description} (${l.hsn}, ${Number(l.rate)}%) ${l.amount}`,
      el('div', { className: 'sub' }, '→ ' + (l.ledger || 'no ledger'))))),
    el('td', { className: 'n' }, i.taxable),
    el('td', { className: 'n' }, ...gst.split('\n').map(t => el('div', {}, t))),
    el('td', { className: 'n' }, i.total, Number(i.roundOff) ? el('div', { className: 'sub' }, 'round off ' + i.roundOff) : null), st);
}

function chooser(p) {
  const many = p.options.length > 1;
  const input = many ? el('select', {}, el('option', { value: '' }, 'Choose ledger'), ...p.options.map(o => el('option', { value: o }, o)))
    : el('input', { placeholder: 'Existing ledger' });
  if (!many) input.setAttribute('list', 'ledgers'); else input.value = p.party;
  input.setAttribute('aria-label', 'Tally ledger for ' + p.invoice.buyer.name);
  const use = el('button', { className: 'ghost' }, 'Use');
  use.onclick = () => busy(use, async () => { await call('party', { invoice: p.invoice.no, ledger: input.value }); });
  const box = el('div', { className: 'row' }, input, use);
  if (p.noParty) {
    const make = el('button', { className: 'ghost' }, 'Create');
    make.title = 'Create this customer in Tally under ' + S.config.partyGroup;
    make.onclick = () => busy(make, async () => { await call('party', { invoice: p.invoice.no, create: true }); return 'Customer created in Tally'; });
    box.append(make);
  }
  return box;
}

function ruleRow(r) {
  const f = (v, name, list) => {
    const i = el('input', { value: v, name });
    i.setAttribute('aria-label', name);
    if (list) i.setAttribute('list', list);
    return i;
  };
  const tax = el('select', { name: 'taxable' }, el('option', { value: 'yes' }, 'Taxable'), el('option', { value: 'no' }, 'Non-taxable'));
  tax.setAttribute('aria-label', 'taxable'); tax.value = r.taxable ? 'yes' : 'no';
  const up = el('button', { className: 'ghost' }, 'Up'), del = el('button', { className: 'ghost' }, 'Remove');
  const tr = el('tr', {}, el('td', {}, f(r.hsn, 'hsn')), el('td', {}, f(r.keyword, 'keyword')), el('td', {}, tax),
    el('td', {}, f(r.ledger, 'ledger', 'ledgers')), el('td', { className: 'nowrap' }, up, ' ', del));
  up.onclick = () => tr.previousElementSibling && tr.previousElementSibling.before(tr);
  del.onclick = () => tr.remove();
  return tr;
}

// Forms are filled when a tab opens, not on every refresh, so typing is never lost.
function fill() {
  $('#rules').replaceChildren(...(S.config.rules || []).map(ruleRow));
  companies(S.config.company ? [S.config.company] : []);
  for (const i of $$('[data-c]')) {
    const v = S.config[i.dataset.c];
    if (i.type === 'checkbox') i.checked = v; else i.value = v ?? '';
  }
  $('[data-c=apiSecret]').placeholder = S.hasSecret ? 'Saved. Type to replace' : '';
}
function companies(list) {
  $('[data-c=company]').replaceChildren(el('option', { value: '' }, 'Press Connect, then choose'), ...list.map(c => el('option', { value: c }, c)));
}
function collect() {
  const c = {};
  for (const i of $$('[data-c]')) c[i.dataset.c] = i.type === 'checkbox' ? i.checked : i.type === 'number' ? Number(i.value) : i.value.trim();
  c.rules = [...$('#rules').children].map(tr => {
    const g = n => tr.querySelector(`[name=${n}]`).value.trim();
    return { hsn: g('hsn'), keyword: g('keyword'), taxable: g('taxable') === 'yes', ledger: g('ledger') };
  }).filter(r => r.ledger);
  return c;
}

for (const b of $$('nav button')) b.onclick = async () => {
  for (const x of $$('nav button')) x.classList.toggle('on', x === b);
  for (const s of $$('main > section')) s.hidden = s.id !== b.dataset.tab;
  say('');
  try {
    await load(); fill();
    if (b.dataset.tab === 'history') $('#log').replaceChildren(...(await call('history')).map(h => el('tr', {},
      el('td', { className: 'nowrap' }, h.time), el('td', {}, h.invoice), el('td', {}, h.party), el('td', { className: 'n' }, h.total),
      el('td', {}, h.state), el('td', {}, h.message))));
  } catch (e) { say(e.message, true); }
};
$('#all').onchange = e => {
  picked.clear();
  if (e.target.checked) for (const p of S.plans.filter(ready)) picked.add(p.invoice.no);
  draw();
};
$('#fetch').onclick = e => busy(e.target, async () => {
  const r = await call('fetch', { from: $('#from').value, to: $('#to').value });
  if (S.config.company) await call('ledgers', {});
  return [`${r.read} invoices read`, ...r.warnings].join('\n');
});
$('#pick').onclick = () => $('#files').click();
$('#files').onchange = e => busy($('#pick'), async () => {
  const out = [];
  for (const f of e.target.files) {
    try { out.push(`${f.name}: ${await call('upload', { name: f.name, content: await f.text() })} read`); }
    catch (x) { out.push(`${f.name}: ${x.message}`); }
  }
  e.target.value = '';
  if (S.config.company) await call('ledgers', {}).catch(x => out.push(x.message));
  return out.join('\n');
});
$('#refresh').onclick = e => busy(e.target, async () => { await call('ledgers', {}); return 'Ledgers and duplicates checked in Tally'; });
$('#post').onclick = e => busy(e.target, async () => {
  const r = await call('post', { invoices: [...picked] });
  return `${r.posted} posted, ${r.failed} failed`;
});
$('#addRule').onclick = () => $('#rules').append(ruleRow({ hsn: '', keyword: '', taxable: true, ledger: '' }));
for (const b of $$('.save')) b.onclick = () => busy(b, async () => { await call('config', collect()); $('[data-c=apiSecret]').value = ''; return 'Saved'; });
$('#companies').onclick = e => busy(e.target, async () => {
  const list = await call('companies', { host: $('[data-c=tallyHost]').value.trim(), port: Number($('[data-c=tallyPort]').value) });
  companies(list);
  const c = $('[data-c=company]');
  c.value = list.includes(S.config.company) ? S.config.company : list.length === 1 ? list[0] : '';
  return list.length ? 'Connected. Choose the company and press Save.' : 'Connected, but no company is open in Tally.';
});
$('#activate').onclick = e => busy(e.target, async () => { await call('license', { key: $('#key').value }); $('#key').value = ''; return 'Licence activated'; });
$('#quit').onclick = async () => { await call('quit', {}).catch(() => {}); document.body.textContent = 'The connector has stopped. You can close this page.'; };

const iso = d => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
const now = new Date();
$('#to').value = iso(now);
$('#from').value = iso(new Date(now.getFullYear(), now.getMonth(), now.getDate() - 7));
load().then(fill).catch(e => say(e.message, true));
