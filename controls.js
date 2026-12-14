// Keep the real select as the form data source, but render the complete menu
// ourselves so the appearance is consistent on desktop and mobile browsers.
(() => {
  document.querySelectorAll('input:not([type="hidden"]), textarea').forEach(input => {
    let error;
    input.addEventListener('invalid', event => {
      event.preventDefault();
      if (!error) {
        error = document.createElement('span');
        error.className = 'custom-field-error';
        error.id = 'field-error-' + Math.random().toString(36).slice(2);
        error.setAttribute('role', 'alert');
        (input.closest('.input-with-icon') || input).after(error);
        const describedBy = input.getAttribute('aria-describedby') || '';
        input.setAttribute('aria-describedby', (describedBy + ' ' + error.id).trim());
      }
      error.textContent = input.validationMessage;
      input.setAttribute('aria-invalid', 'true');
      input.focus();
    });
    input.addEventListener('input', () => {
      if (error) error.textContent = '';
      input.removeAttribute('aria-invalid');
    });
  });
  let serial = 0;
  let closeActive = () => {};
  document.querySelectorAll('select:not([multiple])').forEach(select => {
    const container = document.createElement('div');
    container.className = 'custom-select';
    const trigger = document.createElement('button');
    trigger.type = 'button';
    trigger.className = 'custom-select-trigger';
    trigger.setAttribute('role', 'combobox');
    trigger.setAttribute('aria-haspopup', 'listbox');
    trigger.setAttribute('aria-expanded', 'false');
    const text = document.createElement('span');
    text.className = 'custom-select-value';
    const chevron = document.createElement('span');
    chevron.className = 'custom-select-chevron';
    chevron.setAttribute('aria-hidden', 'true');
    trigger.append(text, chevron);
    const popup = document.createElement('div');
    popup.className = 'custom-select-popup';
    const paymentIcons = select.parentElement.querySelector('[data-payment-icon]');
    if (paymentIcons) popup.classList.add('checkout-method-popup');
    popup.id = 'custom-select-' + (++serial);
    popup.setAttribute('role', 'listbox');
    trigger.setAttribute('aria-controls', popup.id);
    const label = select.getAttribute('aria-label') || Array.from(select.labels || []).map(l => l.textContent.trim().split('\n')[0]).join(' ') || select.name || 'Select';
    trigger.setAttribute('aria-label', label);
    popup.setAttribute('aria-label', label);
    popup.hidden = true;
    const topLayer = typeof popup.showPopover === 'function';
    if (topLayer) popup.setAttribute('popover', 'manual');
    (select.closest('dialog') || document.body).append(popup);
    container.append(trigger);
    select.after(container);
    let open = false;
    let active = -1;
    let options = [];
    function sync() {
      text.textContent = select.selectedOptions[0]?.textContent || 'Select';
      trigger.disabled = select.disabled;
      trigger.classList.toggle('is-placeholder', !select.value);
      trigger.setAttribute('aria-required', select.required ? 'true' : 'false');
    }
    function close(restoreFocus = false) {
      if (!open) return;
      if (topLayer && popup.matches(':popover-open')) popup.hidePopover();
      popup.hidden = true;
      open = false;
      trigger.setAttribute('aria-expanded', 'false');
      trigger.removeAttribute('aria-activedescendant');
      if (restoreFocus) trigger.focus();
    }
    function highlight(index) {
      active = index;
      options.forEach((node, i) => node.classList.toggle('is-active', i === index));
      if (options[index]) {
        trigger.setAttribute('aria-activedescendant', options[index].id);
        options[index].scrollIntoView({block: 'nearest'});
      }
    }
    function choose(index) {
      if (select.options[index]?.disabled) return;
      select.selectedIndex = index;
      select.dispatchEvent(new Event('input', {bubbles: true}));
      select.dispatchEvent(new Event('change', {bubbles: true}));
      trigger.removeAttribute('aria-invalid');
      sync();
      close(true);
    }
    function show() {
      if (select.disabled) return;
      closeActive();
      closeActive = close;
      popup.replaceChildren();
      options = Array.from(select.options).map((option, index) => {
        const node = document.createElement('div');
        node.className = 'custom-select-option';
        node.id = popup.id + '-option-' + index;
        const label = document.createElement('span');
        label.textContent = option.textContent;
        const icon = option.dataset.paymentIcon && paymentIcons?.querySelector('[data-payment-icon-' + option.dataset.paymentIcon + ']');
        if (icon) {
          const mark = document.createElement('span');
          mark.className = 'checkout-payment-icon';
          mark.setAttribute('aria-hidden', 'true');
          const artwork = icon.cloneNode(true);
          artwork.hidden = false;
          mark.append(artwork);
          node.append(mark);
        }
        node.append(label);
        node.setAttribute('role', 'option');
        node.setAttribute('aria-selected', String(select.selectedIndex === index));
        node.setAttribute('aria-disabled', String(option.disabled));
        node.addEventListener('pointerdown', event => event.preventDefault());
        node.addEventListener('click', () => choose(index));
        popup.append(node);
        return node;
      });
      const rect = trigger.getBoundingClientRect();
      const gap = paymentIcons ? 12 : 7;
      const available = Math.max(90, Math.min(280, window.innerHeight - 24));
      popup.style.width = Math.min(rect.width, window.innerWidth - 24) + 'px';
      popup.style.maxHeight = available + 'px';
      popup.style.left = Math.max(12, Math.min(rect.left, window.innerWidth - rect.width - 12)) + 'px';
      popup.style.top = Math.min(rect.bottom + gap, window.innerHeight - 100) + 'px';
      popup.hidden = false;
      if (topLayer) popup.showPopover();
      const height = popup.getBoundingClientRect().height;
      if (rect.bottom + gap + height + 12 > window.innerHeight && rect.top >= height + gap + 12) popup.style.top = rect.top - height - gap + 'px';
      else popup.style.maxHeight = Math.max(90, window.innerHeight - parseFloat(popup.style.top) - 12) + 'px';
      open = true;
      trigger.setAttribute('aria-expanded', 'true');
      highlight(select.selectedIndex);
    }
    trigger.addEventListener('click', event => { event.preventDefault(); open ? close() : show(); });
    trigger.addEventListener('keydown', event => {
      if (event.key === 'Escape') { if (open) { event.preventDefault(); close(true); } return; }
      if (event.key === 'Tab') { close(); return; }
      if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); open ? choose(active) : show(); return; }
      if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
        event.preventDefault();
        if (!open) show();
        const enabled = Array.from(select.options).map((o, i) => o.disabled ? -1 : i).filter(i => i >= 0);
        let at = enabled.indexOf(active);
        if (event.key === 'Home') at = 0;
        else if (event.key === 'End') at = enabled.length - 1;
        else at = Math.max(0, Math.min(enabled.length - 1, at + (event.key === 'ArrowDown' ? 1 : -1)));
        highlight(enabled[at]);
      }
    });
    select.addEventListener('change', sync);
    select.addEventListener('invalid', event => {
      event.preventDefault();
      trigger.setAttribute('aria-invalid', 'true');
      trigger.focus();
      show();
    });
    select.form?.addEventListener('reset', () => setTimeout(sync, 0));
    document.addEventListener('pointerdown', event => { if (!container.contains(event.target) && !popup.contains(event.target)) close(); });
    document.addEventListener('scroll', event => { if (open && !popup.contains(event.target)) close(); }, true);
    document.addEventListener('focusin', event => { if (!container.contains(event.target) && !popup.contains(event.target)) close(); });
    window.addEventListener('resize', () => close());
    select.closest('dialog')?.addEventListener('close', () => close());
    sync();
    select.hidden = true;
  });
})();
