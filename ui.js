const checkout = document.querySelector('[data-checkout]');
if (checkout) {
  const paymentMethod = checkout.querySelector('[data-payment-method]');
  if (paymentMethod) {
    const icons = [...checkout.querySelectorAll('[data-payment-icon] [data-payment-icon-stripe], [data-payment-icon] [data-payment-icon-yoomoney], [data-payment-icon] [data-payment-icon-card], [data-payment-icon] [data-payment-icon-sberpay], [data-payment-icon] [data-payment-icon-nspk]')];
    const iconForMethod = {
      stripe: '[data-payment-icon-stripe]',
      'dukpay/yoomoney': '[data-payment-icon-yoomoney]',
      'dukpay/bank-card': '[data-payment-icon-card]',
      'dukpay/sberpay': '[data-payment-icon-sberpay]',
      nspk: '[data-payment-icon-nspk]',
    };
    const updatePaymentIcon = () => {
      const selected = iconForMethod[paymentMethod.value];
      icons.forEach(icon => { icon.hidden = !selected || !icon.matches(selected); });
    };
    paymentMethod.addEventListener('change', updatePaymentIcon);
    updatePaymentIcon();
  }
  const plan = checkout.querySelector('[name="scheme_id"]');
  if (plan) {
    const updateSummary = () => {
      const selected = plan.selectedOptions[0];
      const amount = selected?.dataset.amount;
      const percent = Number(selected?.dataset.discount || 0);
      const savings = Math.round(Number(amount || 0) * percent / 100);
      const total = Number(amount || 0) - savings;
      const money = value => `${checkout.dataset.currency} ${(value / 100).toFixed(2)}`;
      document.querySelectorAll('[data-price], [data-offer-price]').forEach(node => { node.textContent = amount ? money(total) : '—'; });
      document.querySelectorAll('[data-regular-price]').forEach(node => { node.textContent = amount ? money(Number(amount)) : '—'; });
      document.querySelectorAll('[data-savings]').forEach(node => { node.textContent = `−${money(savings)}`; });
      document.querySelectorAll('[data-discount-percent]').forEach(node => { node.textContent = String(percent); });
      document.querySelectorAll('[data-discount-row], [data-discount-banner]').forEach(node => { node.hidden = !percent || !amount; });
      document.querySelectorAll('[data-renewal-cycle]').forEach(node => { node.textContent = selected?.dataset.cycle?.toLowerCase() || 'at your selected interval'; });
      document.querySelectorAll('[data-summary-cycle]').forEach(node => {
        node.textContent = selected?.dataset.cycle || 'Select a billing cycle';
      });
    };
    plan.addEventListener('change', updateSummary);
    updateSummary();
  }
  checkout.addEventListener('submit', async event => {
    event.preventDefault();
    const button = checkout.querySelector('button[type="submit"]');
    if (button.disabled) return;
    const message = checkout.querySelector('[data-message]');
    button.disabled = true;
    const label = button.querySelector('[data-button-label]');
    button.setAttribute('aria-busy', 'true');
    const idleLabel = label.textContent;
    label.textContent = checkout.dataset.busyLabel || 'Opening secure payment…';
    message.textContent = '';
    try {
      const response = await fetch(checkout.action, {
        method: 'POST',
        body: new URLSearchParams(new FormData(checkout)),
        credentials: 'same-origin',
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      const { url } = await response.json();
      location.assign(url);
    } catch (error) {
      message.textContent = error.message || 'Could not open payment. Please try again.';
      label.textContent = checkout.dataset.busyLabel ? idleLabel : 'Continue to payment';
      button.removeAttribute('aria-busy');
      button.disabled = false;
    }
  });
}

const receipt = document.querySelector('[data-wait]');
if (receipt) {
  let timer;
  let busy = false;
  const started = Date.now();
  async function check() {
    clearTimeout(timer);
    if (busy || document.hidden) return;
    busy = true;
    try {
      const url = new URL(location.href);
      url.searchParams.set('format', 'json');
      const response = await fetch(url, { cache: 'no-store', signal: AbortSignal.timeout(6000) });
      if (response.ok && (await response.json()).status !== 'pending') {
        location.reload();
        return;
      }
    } catch (_) {
      // A temporary network failure can be retried using the same order.
    } finally {
      busy = false;
    }
    const elapsed = Date.now() - started;
    timer = setTimeout(check, elapsed < 15000 ? 1500 : elapsed < 120000 ? 5000 : 20000);
  }
  timer = setTimeout(check, 750);
  document.addEventListener('visibilitychange', check);
}

const completed = document.querySelector('[data-payment-completed][data-origin][data-email]');
const receiptInfo = document.querySelector('[data-receipt-status]');
if (receiptInfo) {
  const reason = receiptInfo.dataset.notifyReason || 'legacy_receipt';
  console.info('[payment-notify] receipt', { status: receiptInfo.dataset.receiptStatus, reason, hasOpener: Boolean(window.opener) });
  if (completed && window.opener) {
    try {
      window.opener.postMessage({ type: 'goxvpn_payment_completed', email: completed.dataset.email }, completed.dataset.origin);
      console.info('[payment-notify] message submitted', { targetOrigin: completed.dataset.origin });
    } catch (error) {
      console.error('[payment-notify] postMessage failed', { name: error.name });
    }
  } else {
    console.info('[payment-notify] not sent', { reason: completed ? 'opener_missing' : reason });
  }
}
