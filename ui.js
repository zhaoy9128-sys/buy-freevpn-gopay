const checkout = document.querySelector('[data-checkout]');
if (checkout) {
  const plan = checkout.querySelector('[name="scheme_id"]');
  if (plan) {
    const updateSummary = () => {
      const selected = plan.selectedOptions[0];
      const amount = selected?.dataset.amount;
      document.querySelectorAll('[data-price]').forEach(node => {
        node.textContent = amount ? `${checkout.dataset.currency} ${(Number(amount) / 100).toFixed(2)}` : '—';
      });
      document.querySelectorAll('[data-summary-cycle]').forEach(node => {
        node.textContent = selected?.dataset.cycle || 'Select a billing cycle';
      });
    };
    plan.addEventListener('change', updateSummary);
    updateSummary();
  }
  checkout.addEventListener('submit', async event => {
    event.preventDefault();
    const button = checkout.querySelector('button');
    if (button.disabled) return;
    const message = checkout.querySelector('[data-message]');
    button.disabled = true;
    const label = button.querySelector('[data-button-label]');
    button.setAttribute('aria-busy', 'true');
    label.textContent = 'Opening secure payment…';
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
      label.textContent = 'Continue to payment';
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

const completed = document.querySelector('[data-origin][data-email]');
if (completed && window.opener) {
  window.opener.postMessage({ type: 'goxvpn_payment_completed', email: completed.dataset.email }, completed.dataset.origin);
}
