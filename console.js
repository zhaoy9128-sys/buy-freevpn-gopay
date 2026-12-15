const shell = document.querySelector('.app-shell');
if (shell) {
  const rail = shell.querySelector('.rail-toggle');
  const menu = shell.querySelector('.nav-toggle');
  const nav = shell.querySelector('#console-nav');
  const mobile = window.matchMedia('(max-width: 900px)');
  rail.hidden = menu.hidden = false;
  for (const link of nav.querySelectorAll('a')) {
    link.title = link.textContent.trim();
    link.setAttribute('aria-label', link.title);
  }
  function toggleRail(compact) {
    shell.classList.toggle('compact', compact);
    rail.title = compact ? '展开侧栏' : '收起侧栏';
    rail.setAttribute('aria-label', rail.title);
    rail.setAttribute('aria-expanded', String(!compact));
  }
  try { toggleRail(localStorage.getItem('console.compact') === '1'); } catch {}
  rail.addEventListener('click', () => {
    const compact = !shell.classList.contains('compact');
    toggleRail(compact);
    try { localStorage.setItem('console.compact', compact ? '1' : '0'); } catch {}
  });
  function showMenu(open) {
    menu.setAttribute('aria-expanded', String(open));
    nav.hidden = mobile.matches && !open;
  }
  showMenu(false);
  mobile.addEventListener('change', () => showMenu(false));
  menu.addEventListener('click', () => showMenu(nav.hidden));
  document.addEventListener('keydown', event => {
    if (mobile.matches && !nav.hidden && event.key === 'Escape') {
      showMenu(false);
      menu.focus();
    }
  });

  // Keep the server-rendered table usable when scripts are disabled.
  for (const table of shell.querySelectorAll('.panel table, .recent-card table')) {
    if (!table.tHead || !table.tBodies.length) continue;
    const headings = Array.from(table.tHead.rows[0].cells, th => th.textContent.trim());
    for (const row of table.tBodies[0].rows) {
      if (row.cells.length !== headings.length) continue;
      for (const cell of row.cells) {
        const content = document.createElement('div');
        content.className = 'cell-content';
        content.append(...cell.childNodes);
        cell.dataset.label = headings[cell.cellIndex];
        cell.append(content);
      }
    }
    table.classList.add('responsive-list');
  }
  for (const note of shell.querySelectorAll('.payment-reference, .payment-result, .catalog-result')) {
    if (note.textContent.trim().length < 28) continue;
    const details = document.createElement('details');
    const label = document.createElement('summary');
    label.textContent = note.classList.contains('payment-reference') ? '查看完整信息' : '查看回执';
    details.className = 'result-detail';
    note.replaceWith(details);
    details.append(label, note);
  }
}

const passwordToggle = document.querySelector('[data-password-toggle]');
if (passwordToggle) {
  const password = document.getElementById(passwordToggle.getAttribute('aria-controls'));
  passwordToggle.hidden = false;
  passwordToggle.addEventListener('click', () => {
    const show = password.type === 'password';
    password.type = show ? 'text' : 'password';
    passwordToggle.textContent = show ? '隐藏密码' : '显示密码';
  });
}

const overview = document.querySelector('[data-overview]');
if (overview) {
  const data = JSON.parse(overview.dataset.overview);
  const points = data.Daily || [];
  const mix = data.Mix || [];
  const revenue = overview.querySelector('[data-chart="revenue"]');
  const donut = overview.querySelector('[data-chart="mix"]');
  const tooltip = overview.querySelector('[data-tooltip]');
  const palette = ['#2563eb', '#0ba58e', '#ed9c35'];
  let chartLayout;
  let hoverIndex = -1;
  let resizeFrame;

  function surface(canvas) {
    const rect = canvas.getBoundingClientRect();
    const ratio = Math.min(window.devicePixelRatio || 1, 2);
    canvas.width = Math.round(rect.width * ratio);
    canvas.height = Math.round(rect.height * ratio);
    const ctx = canvas.getContext('2d');
    ctx.scale(ratio, ratio);
    return { ctx, width: rect.width, height: rect.height };
  }

  function amount(value) {
    return new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: data.Currency,
      maximumFractionDigits: 2,
    }).format(value / 100);
  }

  function drawRevenue() {
    const { ctx, width, height } = surface(revenue);
    if (width < 80 || !points.length) return;
    const left = width < 420 ? 43 : 61;
    const right = width - 28;
    const top = 14;
    const bottom = height - 29;
    const plotWidth = right - left;
    const plotHeight = bottom - top;
    const maxAmount = Math.max(100, ...points.map(point => point.Gross)) * 1.2;
    const maxCount = Math.ceil(Math.max(1, ...points.map(point => point.Count)) / 4) * 4;
    const x = index => left + plotWidth * index / Math.max(1, points.length - 1);
    const y = value => bottom - plotHeight * value / maxAmount;
    chartLayout = { left, right, top, bottom, plotWidth };
    ctx.font = '11px Inter, system-ui, sans-serif';
    ctx.textBaseline = 'middle';

    for (let i = 0; i <= 4; i++) {
      const gridY = top + plotHeight * i / 4;
      ctx.beginPath();
      ctx.strokeStyle = '#edf1f5';
      ctx.lineWidth = 1;
      ctx.moveTo(left, gridY);
      ctx.lineTo(right, gridY);
      ctx.stroke();
      ctx.fillStyle = '#63738c';
      ctx.textAlign = 'right';
      ctx.fillText((maxAmount * (1 - i / 4) / 100).toLocaleString('en-US', { maximumFractionDigits: 1 }), left - 8, gridY, left - 9);
      ctx.textAlign = 'left';
      ctx.fillStyle = '#63738c';
      ctx.fillText(String(Math.ceil(maxCount * (1 - i / 4))), right + 7, gridY, 21);
    }
    const labelEvery = Math.max(1, Math.ceil(points.length / (width < 450 ? 4 : 7)));
    points.forEach((point, index) => {
      if (index % labelEvery === 0 || index === points.length - 1) {
        if (index !== points.length - 1 && points.length - 1 - index < labelEvery / 2) return;
        ctx.textAlign = 'center';
        ctx.fillStyle = '#63738c';
        ctx.fillText(point.Date, x(index), height - 10);
      }
    });

    const gradient = ctx.createLinearGradient(0, top, 0, bottom);
    gradient.addColorStop(0, '#2563eb24');
    gradient.addColorStop(1, '#2563eb01');
    ctx.beginPath();
    ctx.moveTo(x(0), bottom);
    points.forEach((point, index) => ctx.lineTo(x(index), y(point.Gross)));
    ctx.lineTo(x(points.length - 1), bottom);
    ctx.closePath();
    ctx.fillStyle = gradient;
    ctx.fill();

    const barWidth = Math.max(2, Math.min(8, plotWidth / points.length * .35));
    ctx.fillStyle = '#0ba58e3a';
    points.forEach((point, index) => {
      const h = plotHeight * point.Count / maxCount;
      ctx.fillRect(x(index) - barWidth / 2, bottom - h, barWidth, h);
    });
    ctx.beginPath();
    ctx.strokeStyle = '#2563eb';
    ctx.lineWidth = 2;
    ctx.lineJoin = 'round';
    points.forEach((point, index) => {
      if (index === 0) ctx.moveTo(x(index), y(point.Gross));
      else ctx.lineTo(x(index), y(point.Gross));
    });
    ctx.stroke();
    if (hoverIndex >= 0) {
      const point = points[hoverIndex];
      ctx.beginPath();
      ctx.setLineDash([3, 4]);
      ctx.strokeStyle = '#c8d6d1';
      ctx.lineWidth = 1;
      ctx.moveTo(x(hoverIndex), top);
      ctx.lineTo(x(hoverIndex), bottom);
      ctx.stroke();
      ctx.setLineDash([]);
      ctx.beginPath();
      ctx.arc(x(hoverIndex), y(point.Gross), 4, 0, Math.PI * 2);
      ctx.fillStyle = '#fff';
      ctx.fill();
      ctx.strokeStyle = '#2563eb';
      ctx.lineWidth = 2;
      ctx.stroke();
    }
  }

  function drawMix() {
    const { ctx, width, height } = surface(donut);
    const total = mix.reduce((sum, group) => sum + group.Count, 0);
    const radius = Math.min(width, height) / 2 - 12;
    if (radius <= 0) return;
    const cx = width / 2;
    const cy = height / 2;
    ctx.lineWidth = 19;
    ctx.beginPath();
    ctx.strokeStyle = '#eff3f5';
    ctx.arc(cx, cy, radius, 0, Math.PI * 2);
    ctx.stroke();
    let start = -Math.PI / 2;
    mix.forEach((group, index) => {
      if (!total || !group.Count) return;
      const segment = group.Count / total * Math.PI * 2;
      const gap = group.Count < total ? Math.min(.025, segment / 4) : 0;
      ctx.beginPath();
      ctx.strokeStyle = palette[index % palette.length];
      ctx.arc(cx, cy, radius, start + gap, start + segment - gap);
      ctx.stroke();
      start += segment;
    });
  }

  const productBars = Array.from(overview.querySelectorAll('[data-bar-group="products"]'));
  const productMax = Math.max(1, ...productBars.map(bar => Number(bar.dataset.barValue)));
  overview.querySelectorAll('[data-bar-value]').forEach(bar => {
    const max = Number(bar.dataset.barTotal) || productMax;
    bar.style.width = Math.max(0, Math.min(100, Number(bar.dataset.barValue) / max * 100)) + '%';
  });
  revenue.addEventListener('pointermove', event => {
    if (!chartLayout || !points.length) return;
    const rect = revenue.getBoundingClientRect();
    const localX = event.clientX - rect.left;
    hoverIndex = Math.max(0, Math.min(points.length - 1, Math.round((localX - chartLayout.left) / chartLayout.plotWidth * (points.length - 1))));
    const point = points[hoverIndex];
    tooltip.textContent = point.Date + '\n收款 ' + amount(point.Gross) + '\n已付款 ' + point.Count + ' 笔\n退款 ' + amount(point.Refunds);
    tooltip.hidden = false;
    tooltip.style.left = Math.min(Math.max(5, localX + 12), rect.width - tooltip.offsetWidth - 4) + 'px';
    tooltip.style.top = Math.max(0, event.clientY - rect.top - tooltip.offsetHeight - 12) + 'px';
    drawRevenue();
  });
  revenue.addEventListener('pointerleave', () => {
    hoverIndex = -1;
    tooltip.hidden = true;
    drawRevenue();
  });
  const observer = new ResizeObserver(() => {
    cancelAnimationFrame(resizeFrame);
    resizeFrame = requestAnimationFrame(() => {
      drawRevenue();
      drawMix();
    });
  });
  observer.observe(revenue.parentElement);
  observer.observe(donut.parentElement);
}

const paymentLinks = document.querySelector('[data-payment-link-dialog]');
if (paymentLinks) {
  const source = paymentLinks.querySelector('[data-links-source]');
  const output = paymentLinks.querySelector('[data-links-url]');
  const status = paymentLinks.querySelector('[data-links-status]');
  const list = paymentLinks.querySelector('[data-links-list]');
  const template = paymentLinks.querySelector('[data-links-template]');
  const environment = paymentLinks.querySelector('[data-links-environment]');
  const buyer = paymentLinks.querySelector('[data-buyer]');
  const open = paymentLinks.querySelector('[data-links-open]');
  const copy = paymentLinks.querySelector('[data-links-copy]');
  let selected;
  function updatePaymentLinks() {
    const web = source.value === 'web';
    paymentLinks.querySelector('[data-buyer-label]').textContent = web ? '用户邮箱' : '设备 ID';
    const id = buyer.value.trim();
    const path = selected?.dataset[(environment.value === 'test' ? 'test' : 'live') + (web ? 'Web' : 'App')];
    const valid = web ? /^[^@ ]+@[^@ ]+$/.test(id) : /^[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?$/i.test(id);
    const link = path ? location.origin + path : '';
    output.value = id && link ? link.replace('&userid={userid}', '').replace(web ? '{email}' : '{device_id}', encodeURIComponent(id)) : link;
    open.hidden = !link || !valid;
    if (open.hidden) open.removeAttribute('href');
    else open.href = output.value;
    copy.disabled = !link || (!!id && !valid);
    status.textContent = !link ? '暂无可用链接' : !id ? '模板中的占位符由中台替换。' : !valid ? '请检查用户信息。' : '打开链接会创建付款订单。';
  }
  function selectLink(button) {
    selected = button;
    list.querySelectorAll('button').forEach(item => {
      item.classList.toggle('selected', item === button);
      item.setAttribute('aria-pressed', String(item === button));
    });
    updatePaymentLinks();
  }
  document.querySelectorAll('[data-product-links]').forEach(button => {
    button.addEventListener('click', () => {
      const product = JSON.parse(button.dataset.productOptions);
      paymentLinks.querySelector('[data-links-product]').textContent = product.name;
      buyer.value = '';
      environment.value = environment.querySelector('[selected]')?.value || 'test';
      environment.dispatchEvent(new Event('change', { bubbles: true }));
      list.replaceChildren();
      function addGroup(title, price, links, testLinks, prefix, first) {
        const options = template.content.firstElementChild.cloneNode(true);
        const amount = product.currency + ' ' + (price / 100).toFixed(2);
        for (const [method, key] of [['stripe', prefix], ['yoomoney', prefix + 'yoomoney_']]) {
          const item = options.querySelector('[data-link-' + method + ']');
          if (!links[key + 'web']) { item.remove(); continue; }
          item.dataset.liveWeb = links[key + 'web'];
          item.dataset.liveApp = links[key + 'app'];
          item.dataset.testWeb = testLinks[key + 'web'];
          item.dataset.testApp = testLinks[key + 'app'];
          item.querySelector('[data-rate]').textContent = method === 'yoomoney' ? '折算 RUB' + (prefix ? '' : ' · 每期同价') :
            first < price ? '首期 ' + product.currency + ' ' + (first / 100).toFixed(2) : amount;
          item.addEventListener('click', () => selectLink(item));
        }
        if (!options.children.length) return;
        const heading = document.createElement('h3');
        heading.textContent = title + ' · ' + amount;
        list.append(heading, options);
      }
      if (!button.dataset.scheme && product.one_time.enabled) addGroup('单次购买', product.one_time.amount_minor, product.payment_links, product.test_payment_links, 'one_time_');
      for (const plan of product.plans) {
        if (!plan.active || (button.dataset.scheme && button.dataset.scheme !== plan.scheme_id)) continue;
        const unit = {day:'天', week:'周', month:'个月', year:'年'}[plan.period];
        addGroup('订阅链接 · 每 ' + plan.interval + ' ' + unit + ' · ' + plan.scheme_id, plan.amount_minor, plan.payment_links, plan.test_payment_links, '', plan.first_payment_amount_minor);
      }
      selectLink(list.querySelector('button'));
      paymentLinks.showModal();
    });
  });
  source.addEventListener('change', () => { buyer.value = ''; updatePaymentLinks(); });
  environment.addEventListener('change', updatePaymentLinks);
  buyer.addEventListener('input', updatePaymentLinks);
  paymentLinks.addEventListener('close', () => { buyer.value = ''; output.value = ''; open.removeAttribute('href'); });
  paymentLinks.querySelector('[data-links-close]').addEventListener('click', () => paymentLinks.close());
  paymentLinks.addEventListener('click', event => { if (event.target === paymentLinks) paymentLinks.close(); });
  paymentLinks.querySelector('[data-links-copy]').addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(output.value); status.textContent = '链接已复制。'; }
    catch (_) { output.focus(); output.select(); status.textContent = '请复制已选中的链接。'; }
  });
}

const apiCredentials = document.querySelector('[data-api-credentials-dialog]');
if (apiCredentials && typeof apiCredentials.showModal === 'function') {
  const output = apiCredentials.querySelector('[data-api-headers]');
  const copy = apiCredentials.querySelector('[data-api-copy]');
  const status = apiCredentials.querySelector('[data-api-status]');
  let request;

  document.querySelectorAll('[data-api-credentials]').forEach(link => {
    link.addEventListener('click', async event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault();
      request?.abort();
      const current = new AbortController();
      request = current;
      output.value = '';
      copy.disabled = true;
      status.textContent = '正在读取凭据…';
      apiCredentials.showModal();
      try {
        const response = await fetch(link.href, {
          credentials: 'same-origin', cache: 'no-store', signal: current.signal,
        });
        if (!response.ok) throw new Error('Credentials unavailable');
        const {client_id, token} = await response.json();
        if (!client_id || !token) throw new Error('Credentials unavailable');
        if (!apiCredentials.open || current.signal.aborted) return;
        output.value = `X-Client-Id: ${client_id}\nAuthorization: Bearer ${token}`;
        copy.disabled = false;
        status.textContent = '';
      } catch (_) {
        if (apiCredentials.open && !current.signal.aborted) {
          status.textContent = '无法读取凭据，请重新登录后台后重试。';
        }
      }
    });
  });
  apiCredentials.addEventListener('close', () => {
    if (apiCredentials.open) return;
    request?.abort();
    output.value = '';
    copy.disabled = true;
    status.textContent = '';
  });
  copy.addEventListener('click', async () => {
    const current = request;
    try {
      await navigator.clipboard.writeText(output.value);
      if (apiCredentials.open && current === request) status.textContent = '请求头已复制。';
    } catch (_) {
      if (!apiCredentials.open || current !== request) return;
      output.focus();
      output.select();
      status.textContent = '请复制已选中的请求头。';
    }
  });
}
const paymentSettings = document.querySelector('.payment-settings');
if (paymentSettings) {
  const feedback = paymentSettings.querySelector('[data-payment-copy-feedback]');
  let dismiss;
  paymentSettings.addEventListener('click', async event => {
    const button = event.target.closest('[data-payment-copy]');
    if (!button) return;
    const field = document.getElementById(button.dataset.paymentCopy);
    if (!field) return;
    clearTimeout(dismiss);
    try {
      await navigator.clipboard.writeText(field.value);
      feedback.textContent = '已复制';
    } catch (_) {
      field.focus();
      field.select();
      feedback.textContent = '已选中文本，请手动复制';
    }
    dismiss = setTimeout(() => { feedback.textContent = ''; }, 2800);
  });
}
