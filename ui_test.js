const { test } = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

test('switching between YooMoney and Stripe updates both checkout totals and logos', () => {
  let changeMethod;
  const prices = [{textContent: ''}, {textContent: ''}];
  const stripe = {matches: selector => selector === '[data-payment-icon-stripe]'};
  const yoomoney = {matches: selector => selector === '[data-payment-icon-yoomoney]'};
  const method = {
    value: 'stripe',
    dataset: {basePrice: 'USD 6.99', yoomoneyPrice: 'RUB 567.83'},
    addEventListener: (_, listener) => { changeMethod = listener; },
  };
  const checkout = {
    querySelector: selector => selector === '[data-payment-method]' ? method : null,
    querySelectorAll: () => [stripe, yoomoney],
    addEventListener() {},
  };
  const document = {
    querySelector: selector => selector === '[data-checkout]' ? checkout : null,
    querySelectorAll: selector => selector === '[data-price]' ? prices : [],
  };
  vm.runInNewContext(fs.readFileSync(__dirname + '/ui.js', 'utf8'), {document});
  assert.deepEqual(prices.map(node => node.textContent), ['USD 6.99', 'USD 6.99']);
  method.value = 'dukpay/yoomoney';
  changeMethod();
  assert.deepEqual(prices.map(node => node.textContent), ['RUB 567.83', 'RUB 567.83']);
  assert.equal(stripe.hidden, true);
  assert.equal(yoomoney.hidden, false);
  method.value = 'stripe';
  changeMethod();
  assert.deepEqual(prices.map(node => node.textContent), ['USD 6.99', 'USD 6.99']);
  assert.equal(stripe.hidden, false);
  assert.equal(yoomoney.hidden, true);
});

test('billing summary preserves option labels and restores payment button on failure', async () => {
  const handlers = {};
  const option = { dataset: { amount: '1699', cycle: 'Every 3 months', discount: '30' }, textContent: 'USD 16.99 · Every 3 months' };
  const plan = { selectedOptions: [option], addEventListener: (name, fn) => { handlers[name] = fn; } };
  const prices = [{ textContent: '' }, { textContent: '' }];
  const cycles = [{ textContent: '' }, { textContent: '' }];
  const regular = [{ textContent: '' }], savings = [{ textContent: '' }], percents = [{ textContent: '' }], rows = [{hidden:true}];
  const label = { textContent: 'Continue to payment' };
  const message = { textContent: '' };
  const attributes = {};
  const button = { disabled: false, querySelector: () => label, setAttribute: (key, value) => { attributes[key] = value; }, removeAttribute: key => { delete attributes[key]; } };
  const checkout = { action: '/api/payment', dataset: { currency: 'USD' }, querySelector: selector => selector === 'button[type="submit"]'  ? button : selector === '[data-message]' ? message : selector === '[name="scheme_id"]' ? plan : null, addEventListener: (name, fn) => { handlers[name] = fn; } };
  const document = { querySelector: selector => selector === '[data-checkout]' ? checkout : null, querySelectorAll: selector => ({'[data-price], [data-offer-price]': prices, '[data-regular-price]': regular, '[data-savings]': savings, '[data-discount-percent]': percents, '[data-discount-row], [data-discount-banner]': rows, '[data-summary-cycle]': cycles, '[data-renewal-cycle]': []}[selector] || []) };
  vm.runInNewContext(fs.readFileSync(__dirname + '/ui.js', 'utf8'), { document, URLSearchParams, FormData: class { *[Symbol.iterator]() {} }, fetch: async () => ({ ok: false, text: async () => 'Please retry.' }) });
  assert.equal(option.textContent, 'USD 16.99 · Every 3 months');
  assert.equal(prices[0].textContent, 'USD 11.89');
  assert.equal(regular[0].textContent, 'USD 16.99');
  assert.equal(savings[0].textContent, '−USD 5.10');
  assert.equal(percents[0].textContent, '30');
  assert.equal(rows[0].hidden, false);
  assert.equal(cycles[0].textContent, 'Every 3 months');
  plan.selectedOptions = [{ dataset: {} }];
  handlers.change();
  assert.equal(prices[0].textContent, '—');
  assert.equal(rows[0].hidden,true);
  assert.equal(cycles[0].textContent, 'Select a billing cycle');
  await handlers.submit({ preventDefault() {} });
  assert.equal(message.textContent, 'Please retry.');
  assert.equal(label.textContent, 'Continue to payment');
  assert.equal(button.disabled, false);
  assert.equal(attributes['aria-busy'], undefined);
});

test('only a completed web receipt notifies its opener using the configured origin', () => {
  const script = fs.readFileSync(__dirname + '/ui.js', 'utf8');
  const html = fs.readFileSync(__dirname + '/ui.html', 'utf8');
  assert.match(html, /\{\{if and \.Origin \(eq \.Order.Status "completed"\) \.Order.Email\}\}data-payment-completed/);
  const calls = [];
  const receipt = { dataset: { origin: 'https://xxvpn.co', email: 'buyer@example.com' } };
  const selector = '[data-payment-completed][data-origin][data-email]';
  const run = (node, opener) => vm.runInNewContext(script, {
    document: { querySelector: query => query === selector ? node : query === '[data-receipt-status]' ? { dataset: { receiptStatus: node ? 'completed' : 'pending', notifyReason: node ? 'ready' : 'payment_not_completed' } } : null },
    window: { opener }, console,
  });
  run(receipt, { postMessage: (message, origin) => calls.push({ type: message.type, email: message.email, origin }) });
  assert.deepEqual(calls, [{ type: 'goxvpn_payment_completed', email: 'buyer@example.com', origin: 'https://xxvpn.co' }]);
  run(null, { postMessage: () => assert.fail('non-completed receipt must not notify') });
  run(receipt, null);
});

test('DukPay renders the channel selector without carrier billing fields', () => {
  const html = fs.readFileSync(__dirname + '/ui.html', 'utf8');
  assert.match(html, /type="radio" name="dukpay_channel" value="{{.Code}}"/);
  assert.doesNotMatch(html, /name="dukpay_phone"/);
});
